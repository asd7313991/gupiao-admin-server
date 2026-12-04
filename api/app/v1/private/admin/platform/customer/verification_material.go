package customer

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"image"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"api-server/api/response"
	"api-server/config"
	"api-server/db/pgdb"
	"api-server/db/pgdb/system"
	"api-server/util/verificationmaterial"
)

func UploadVerificationMaterial(c *gin.Context) {
	uploadVerificationMaterial(c, pgdb.GetClient)
}

func uploadVerificationMaterial(c *gin.Context, getDB func() *gorm.DB) {
	c.Header("Cache-Control", "no-store")
	// 限制整个请求体，避免 multipart 解析前接收无限大小的材料。
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 9*1024*1024)
	if err := c.Request.ParseMultipartForm(9 * 1024 * 1024); err != nil {
		response.ReturnError(c, response.INVALID_ARGUMENT, "上传请求无效或超过大小限制")
		return
	}
	defer c.Request.MultipartForm.RemoveAll()
	id, err := strconv.ParseUint(c.PostForm("id"), 10, 32)
	kind := c.PostForm("kind")
	fields := map[string]string{"front": "id_card_front", "back": "id_card_back", "face": "verification_face"}
	field, valid := fields[kind]
	if err != nil || id == 0 || !valid {
		response.ReturnError(c, response.INVALID_ARGUMENT, "客户或材料类型无效")
		return
	}
	file, err := c.FormFile("file")
	limit := int64(8 * 1024 * 1024)
	if kind == "face" {
		limit = 2 * 1024 * 1024
	}
	if err != nil || file.Size <= 0 || file.Size > limit {
		response.ReturnError(c, response.INVALID_ARGUMENT, "身份证照片不能超过8MB，正脸照片不能超过2MB")
		return
	}
	source, err := file.Open()
	if err != nil {
		response.ReturnError(c, response.INVALID_ARGUMENT, "读取照片失败")
		return
	}
	defer source.Close()
	data, err := io.ReadAll(io.LimitReader(source, limit+1))
	if err != nil || int64(len(data)) > limit {
		response.ReturnError(c, response.INVALID_ARGUMENT, "读取照片失败或超过大小限制")
		return
	}
	extension := ".jpg"
	if kind == "face" {
		data, err = verificationmaterial.NormalizeFace(data)
	} else {
		var format string
		var dimensions image.Config
		dimensions, format, err = image.DecodeConfig(bytes.NewReader(data))
		if err == nil && (format != "jpeg" && format != "png" || dimensions.Width > 12000 || dimensions.Height > 12000 || int64(dimensions.Width)*int64(dimensions.Height) > 24_000_000) {
			err = fmt.Errorf("身份证照片仅支持JPEG或PNG，最长边12000像素，总像素不超过2400万")
		}
		if err == nil {
			_, _, err = image.Decode(bytes.NewReader(data))
		}
		if format == "png" {
			extension = ".png"
		}
	}
	if err != nil {
		response.ReturnError(c, response.INVALID_ARGUMENT, "照片内容或尺寸无效，请上传有效的JPEG或PNG图片")
		return
	}
	if !filepath.IsAbs(config.VerificationStorageDir) {
		response.ReturnError(c, response.UNAVAILABLE, "认证材料存储未正确配置")
		return
	}
	db := getDB()
	var customer system.Customer
	if err := db.First(&customer, uint(id)).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.ReturnError(c, response.NOT_FOUND, "客户不存在")
		} else {
			response.ReturnError(c, response.DATA_LOSS, "读取客户资料失败")
		}
		return
	}
	directory := filepath.Join(config.VerificationStorageDir, strconv.FormatUint(id, 10))
	if err := os.MkdirAll(directory, 0o700); err != nil {
		response.ReturnError(c, response.DATA_LOSS, "创建材料目录失败")
		return
	}
	fileID := make([]byte, 16)
	if _, err := rand.Read(fileID); err != nil {
		response.ReturnError(c, response.INTERNAL, "生成材料编号失败")
		return
	}
	path := filepath.Join(directory, fmt.Sprintf("%x%s", fileID, extension))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		removeVerificationUpload(path)
		response.ReturnError(c, response.DATA_LOSS, "保存认证照片失败")
		return
	}
	updates := map[string]any{field: path, "verified": system.StatusDisabled, "verification_remark": "", "verification_certify_id": ""}
	if kind == "face" {
		updates["verification_face_at"] = time.Now().Unix()
	}
	result := db.Model(&customer).Updates(updates)
	if result.Error != nil || result.RowsAffected == 0 {
		removeVerificationUpload(path)
		response.ReturnError(c, response.DATA_LOSS, "保存材料记录失败，请刷新客户资料后重试")
		return
	}
	response.ReturnData(c, toResponse(customer))
}

func removeVerificationUpload(path string) {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		zap.L().Error("清理未保存的认证照片失败", zap.Error(err))
	}
}

func checkVerificationPhotos(customer system.Customer) error {
	for _, path := range []string{customer.IDCardFront, customer.IDCardBack} {
		if !isVerificationMaterial(path) {
			return fmt.Errorf("请先补齐身份证正面和背面照片")
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("身份证照片不存在或无法读取，请重新上传")
		}
	}
	if err := verificationmaterial.CheckFace(config.VerificationStorageDir, customer.VerificationFace); err != nil {
		return err
	}
	return nil
}
