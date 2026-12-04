package customer

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/callbacks"

	"api-server/api/response"
	"api-server/config"
	"api-server/db/pgdb/system"
	"api-server/util/verificationmaterial"
)

func verificationPhotoFixture(t *testing.T) []byte {
	t.Helper()
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 160, 160))); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func verificationStorage(t *testing.T) string {
	t.Helper()
	previous := config.VerificationStorageDir
	config.VerificationStorageDir = t.TempDir()
	t.Cleanup(func() { config.VerificationStorageDir = previous })
	return config.VerificationStorageDir
}

func uploadPhotoRequest(t *testing.T, data []byte, kind string, handler gin.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for key, value := range map[string]string{"id": "7", "kind": kind} {
		if err := writer.WriteField(key, value); err != nil {
			t.Fatal(err)
		}
	}
	part, err := writer.CreateFormFile("file", "photo.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/", &body)
	context.Request.Header.Set("Content-Type", writer.FormDataContentType())
	handler(context)
	return recorder
}

func TestAdminVerificationPhotoUploadAndApprove(t *testing.T) {
	root := verificationStorage(t)
	customer := &system.Customer{Model: gorm.Model{ID: 7}, Verified: 1, Status: 2, Balance: 99,
		VerificationRemark: "原审核", VerificationCertifyID: "旧人证比对编号"}
	db, _ := verificationTestDB(t, []*system.Customer{customer}, false)
	if err := db.Callback().Update().Replace("gorm:update", func(tx *gorm.DB) {
		callbacks.ConvertToAssignments(tx.Statement)
		*customer = *tx.Statement.Model.(*system.Customer)
		tx.RowsAffected = 1
	}); err != nil {
		t.Fatal(err)
	}
	photo := verificationPhotoFixture(t)
	for _, kind := range []string{"front", "back", "face"} {
		recorder := uploadPhotoRequest(t, photo, kind, func(c *gin.Context) {
			uploadVerificationMaterial(c, func() *gorm.DB { return db })
		})
		if !bytes.Contains(recorder.Body.Bytes(), []byte(`"code":200`)) {
			t.Fatalf("上传%s失败：%s", kind, recorder.Body.String())
		}
		if customer.Verified != 2 || customer.VerificationRemark != "" || customer.VerificationCertifyID != "" ||
			customer.Balance != 99 || customer.Status != 2 {
			t.Fatalf("上传只应重置认证，不能改资金或账户状态：%+v", customer)
		}
		var payload struct {
			Data struct {
				IDCardFront      string `json:"id_card_front"`
				IDCardBack       string `json:"id_card_back"`
				VerificationFace string `json:"verification_face"`
			} `json:"data"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		preview := map[string]string{"front": payload.Data.IDCardFront, "back": payload.Data.IDCardBack, "face": payload.Data.VerificationFace}[kind]
		if !strings.HasPrefix(preview, "data:image/") || recorder.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("不能返回认证材料磁盘路径或允许缓存")
		}
	}
	if err := checkVerificationPhotos(*customer); err != nil {
		t.Fatal(err)
	}
	if customer.VerificationFaceAt == 0 || filepath.Dir(customer.VerificationFace) != filepath.Join(root, "7") {
		t.Fatal("照片必须属于指定客户私有目录，并记录正脸照片接收时间")
	}
	if err := verificationmaterial.CheckFace(root, customer.VerificationFace); err != nil {
		t.Fatal(err)
	}
	previous := customer.IDCardFront
	recorder := uploadPhotoRequest(t, photo, "front", func(c *gin.Context) {
		uploadVerificationMaterial(c, func() *gorm.DB { return db })
	})
	if !bytes.Contains(recorder.Body.Bytes(), []byte(`"code":200`)) || customer.IDCardFront == previous {
		t.Fatal("替换照片必须生成新文件")
	}
	if _, err := os.Stat(previous); err != nil {
		t.Fatal("不能删除仍可能被并发读取的旧照片")
	}
	// 审核沿用原有更新实现，同时要求三张文件存在并限定材料版本。
	db, writes := verificationTestDB(t, []*system.Customer{customer}, false)
	code, message := verificationRequest(t, `{"id":7,"verified":1,"require_materials":true,"remark":"人工核对通过"}`, func(c *gin.Context) {
		reviewVerification(c, func() *gorm.DB { return db })
	})
	if code != 200 || customer.Verified != 1 || len(*writes) != 1 || len((*writes)[0].Exprs) < 2 {
		t.Fatalf("三张真实照片应支持一次提交并通过：%d %s", code, message)
	}
}

func TestAdminVerificationPhotoRejectsInvalidUploads(t *testing.T) {
	root := verificationStorage(t)
	for _, tc := range []struct {
		name, kind string
		data       []byte
	}{
		{"材料类型错误", "video", verificationPhotoFixture(t)},
		{"伪造图片", "front", []byte("not an image")},
		{"损坏图片", "front", verificationPhotoFixture(t)[:40]},
		{"正脸超限", "face", make([]byte, 2*1024*1024+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := uploadPhotoRequest(t, tc.data, tc.kind, func(c *gin.Context) {
				uploadVerificationMaterial(c, func() *gorm.DB {
					t.Fatal("无效上传不能访问数据库")
					return nil
				})
			})
			if bytes.Contains(recorder.Body.Bytes(), []byte(`"code":200`)) {
				t.Fatalf("必须拒绝无效上传：%s", recorder.Body.String())
			}
		})
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatal("无效上传不能保存文件")
	}
}

func TestAdminVerificationUploadFailureCleansNewFile(t *testing.T) {
	root := verificationStorage(t)
	customer := &system.Customer{Model: gorm.Model{ID: 7}, Verified: 1}
	db, _ := verificationTestDB(t, []*system.Customer{customer}, true)
	recorder := uploadPhotoRequest(t, verificationPhotoFixture(t), "front", func(c *gin.Context) {
		uploadVerificationMaterial(c, func() *gorm.DB { return db })
	})
	files, err := os.ReadDir(filepath.Join(root, "7"))
	if err != nil || len(files) != 0 || customer.Verified != 1 ||
		bytes.Contains(recorder.Body.Bytes(), []byte(`"code":200`)) {
		t.Fatalf("记录保存失败必须清理新文件且不能改变认证状态：%s %v", recorder.Body.String(), err)
	}
}

func TestReviewRequiresMaterialsAndRejectsChangedFiles(t *testing.T) {
	root := verificationStorage(t)
	photo := verificationPhotoFixture(t)
	path := filepath.Join(root, "front.png")
	if err := os.WriteFile(path, photo, 0o600); err != nil {
		t.Fatal(err)
	}
	face, err := verificationmaterial.NormalizeFace(photo)
	if err != nil {
		t.Fatal(err)
	}
	facePath := filepath.Join(root, "face.jpg")
	if err := os.WriteFile(facePath, face, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name          string
		customer      system.Customer
		changeOnWrite bool
	}{
		{"材料不完整", system.Customer{IDCardFront: path}, false},
		{"照片已删除", system.Customer{IDCardFront: path, IDCardBack: path + ".missing", VerificationFace: facePath}, false},
		{"并发替换", system.Customer{IDCardFront: path, IDCardBack: path, VerificationFace: facePath}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.customer.ID, tc.customer.Verified = 7, 2
			db, writes := verificationTestDB(t, []*system.Customer{&tc.customer}, false)
			if tc.changeOnWrite {
				if err := db.Callback().Update().Replace("gorm:update", func(tx *gorm.DB) {
					tx.RowsAffected = 0
				}); err != nil {
					t.Fatal(err)
				}
			}
			code, message := verificationRequest(t, `{"id":7,"verified":1,"require_materials":true}`, func(c *gin.Context) {
				reviewVerification(c, func() *gorm.DB { return db })
			})
			if code != response.FAILED_PRECONDITION.Code || tc.customer.Verified != 2 || len(*writes) != 0 {
				t.Fatalf("不能审核缺失或已变更的材料：%d %s", code, message)
			}
		})
	}
}
