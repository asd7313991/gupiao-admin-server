package setting

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"api-server/api/app/v1/open/mobile"
	"api-server/config"
	"api-server/db/pgdb"
	"api-server/db/pgdb/system"
	"api-server/util/customerservice"
	"api-server/util/fundfreeze"
)

func TestSystemSettingRejectsInvalidSaleReleaseMode(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, value := range []string{`"bad"`, `null`, `1`, `""`} {
		recorder := httptest.NewRecorder()
		context, _ := gin.CreateTestContext(recorder)
		context.Request = httptest.NewRequest(http.MethodPut, "/", bytes.NewBufferString(`{"recharge":{"saleFundsReleaseMode":`+value+`}}`))
		context.Request.Header.Set("Content-Type", "application/json")
		SaveSystemSetting(context)
		var result struct {
			Code int `json:"code"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || result.Code != 400 {
			t.Fatalf("非法模式必须在数据库操作前拒绝：%s，%v", recorder.Body.String(), err)
		}
	}
}

func TestSystemSettingLogoRoundTripIntegration(t *testing.T) {
	dsn := os.Getenv("SYSTEM_SETTING_TEST_DSN")
	if dsn == "" {
		t.Skip("SYSTEM_SETTING_TEST_DSN is not configured")
	}
	t.Chdir(t.TempDir())
	root, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	rootSQL, err := root.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer rootSQL.Close()
	schema := fmt.Sprintf("system_setting_%d", time.Now().UnixNano())
	if err := root.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := root.Exec("DROP SCHEMA " + schema + " CASCADE").Error; err != nil {
			t.Error(err)
		}
	}()
	config.PgsqlDSN = dsn + " search_path=" + schema
	db := pgdb.GetClient()
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	if err := db.AutoMigrate(&system.AppSystemSetting{}); err != nil {
		t.Fatal(err)
	}
	original := `{"branding":{"productName":"Test","logo":""},"trade":{"buyCommission":0,"stampDuty":0.0005,"morningStart":"09:30:00","allDay":false},"links":{"aQuote":"https://quotes.example.com/","hkdRate":0.89,"customerService":"https://chat.example.com/"},"customerServiceHTML":{"content":"<!doctype html><html></html>","name":"chatlink.html"}}`
	row := system.AppSystemSetting{Config: original}
	if err := db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	var originalConfig map[string]any
	if err := json.Unmarshal([]byte(original), &originalConfig); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/settings", GetSystemSetting)
	router.PUT("/settings", SaveSystemSetting)
	router.POST("/logo", UploadBrandLogo)
	router.GET("/api/v1/open/mobile/branding/logo", mobile.MobileBrandLogo)
	call := func(method, path, contentType string, body []byte) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, bytes.NewReader(body))
		request.Header.Set("Content-Type", contentType)
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}
	readConfig := func() map[string]any {
		t.Helper()
		recorder := call(http.MethodGet, "/settings", "", nil)
		var result struct {
			Code int
			Data map[string]any
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || result.Code != 200 {
			t.Fatalf("read failed: %s (%v)", recorder.Body.String(), err)
		}
		for _, key := range []string{"branding", "trade", "links"} {
			if _, ok := result.Data[key].(map[string]any); !ok {
				t.Fatalf("%s must be a JSON object, got %T: %v", key, result.Data[key], result.Data[key])
			}
		}
		if _, ok := result.Data[customerservice.HTMLConfigKey]; ok {
			t.Fatal("settings response must not expose customer service HTML")
		}
		return result.Data
	}
	settings := readConfig()
	if !reflect.DeepEqual(settings["trade"], originalConfig["trade"]) {
		t.Fatal("reading settings changed trade values or types")
	}
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 3, 2))); err != nil {
		t.Fatal(err)
	}
	var upload bytes.Buffer
	writer := multipart.NewWriter(&upload)
	part, err := writer.CreateFormFile("file", "logo.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(picture.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	uploaded := call(http.MethodPost, "/logo", writer.FormDataContentType(), upload.Bytes())
	var result struct {
		Code int
		Data struct {
			Logo string `json:"logo"`
			URL  string `json:"logo_url"`
		}
	}
	if err := json.Unmarshal(uploaded.Body.Bytes(), &result); err != nil || result.Code != 200 || result.Data.Logo == "" {
		t.Fatalf("logo upload failed: %s (%v)", uploaded.Body.String(), err)
	}
	if _, err := os.Stat(filepath.Join("static", "branding", result.Data.Logo)); err != nil {
		t.Fatalf("uploaded logo was not stored: %v", err)
	}
	settings["branding"].(map[string]any)["logo"] = result.Data.Logo
	settings["links"].(map[string]any)["customerService"] = "https://stale.example.com/"
	body, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	saved := call(http.MethodPut, "/settings", "application/json", body)
	var status struct{ Code int }
	if err := json.Unmarshal(saved.Body.Bytes(), &status); err != nil || status.Code != 200 {
		t.Fatalf("settings save failed: %s (%v)", saved.Body.String(), err)
	}
	reloaded := readConfig()
	if reloaded["branding"].(map[string]any)["logo"] != result.Data.Logo ||
		!reflect.DeepEqual(reloaded["trade"], originalConfig["trade"]) ||
		!reflect.DeepEqual(reloaded["links"], originalConfig["links"]) {
		t.Fatal("saved settings must retain logo, trade values and independent customer service link")
	}
	for _, mode := range []fundfreeze.ReleaseMode{fundfreeze.Anytime, fundfreeze.Weekdays, fundfreeze.Calendar} {
		reloaded["recharge"] = map[string]any{"saleFundsReleaseMode": mode, "withdrawStart": "09:30:00", "withdrawEnd": "15:00:00"}
		body, err := json.Marshal(reloaded)
		if err != nil {
			t.Fatal(err)
		}
		saved := call(http.MethodPut, "/settings", "application/json", body)
		if err := json.Unmarshal(saved.Body.Bytes(), &status); err != nil || status.Code != 200 {
			t.Fatalf("模式保存失败：%s，%v", saved.Body.String(), err)
		}
		reloaded = readConfig()
		recharge, ok := reloaded["recharge"].(map[string]any)
		if !ok || recharge["saleFundsReleaseMode"] != string(mode) || recharge["withdrawStart"] != "09:30:00" || recharge["withdrawEnd"] != "15:00:00" {
			t.Fatalf("模式和原时段必须原样读回：%+v", reloaded["recharge"])
		}
	}
	var stored system.AppSystemSetting
	if err := db.First(&stored, row.ID).Error; err != nil {
		t.Fatal(err)
	}
	var storedConfig map[string]any
	if err := json.Unmarshal([]byte(stored.Config), &storedConfig); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(storedConfig[customerservice.HTMLConfigKey], originalConfig[customerservice.HTMLConfigKey]) {
		t.Fatal("saving settings must preserve customer service HTML")
	}
	logo := call(http.MethodGet, result.Data.URL, "", nil)
	if logo.Code != http.StatusOK || !bytes.Equal(logo.Body.Bytes(), picture.Bytes()) {
		t.Fatalf("saved logo must be publicly readable: HTTP %d", logo.Code)
	}
}
