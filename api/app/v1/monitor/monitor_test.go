package monitor

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"api-server/api/auth"
	"api-server/api/middleware"
	"api-server/api/response"
	"api-server/config"
	"api-server/db/pgdb/system"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const testSession = "f718c9a8-301b-4cef-b631-0abf10000000"
const testEvent = "f718c9a8-301b-4cef-b631-0abf10000001"

func TestRequestKindAndSanitization(t *testing.T) {
	for _, tt := range []struct {
		status, code int
		ms           int64
		want         string
	}{
		{200, 200, 2999, "success"}, {200, 200, 3000, "slow"}, {200, 401, 1, "business"},
		{200, 500, 3000, "business"}, {502, 0, 1, "http"},
	} {
		if got := requestKind(tt.status, tt.code, tt.ms); got != tt.want {
			t.Fatalf("%+v => %q", tt, got)
		}
	}
	for raw, want := range map[string]string{
		"/api/v1/open/mobile/auth/login?phone=secret&password=hidden": "/api/v1/open/mobile/auth/login",
		"/api/v1/open/mobile/securities/600000.SH?token=hidden":       "/api/v1/open/mobile/securities/:value",
		"/verification/material/secretAlphaToken":                     "/verification/material/:value",
		"https://private.example/path":                                "/:external",
	} {
		if got := SafePath(raw); got != want {
			t.Fatalf("SafePath(%q)=%q", raw, got)
		}
	}
	resolver, err := NewResolver("127.0.0.1/32, 192.0.2.0/24")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.8, 192.0.2.20")
	for _, tt := range []struct{ peer, ip, source string }{
		{"127.0.0.1:12", "203.0.113.8", "forwarded"},
		{"198.51.100.4:12", "198.51.100.4", "peer"},
	} {
		req.RemoteAddr = tt.peer
		ip, _, source := resolver.IP(req)
		if ip != tt.ip || source != tt.source {
			t.Fatalf("incorrect trusted chain: %s %s", ip, source)
		}
	}
}

func TestObserveBusinessErrorAndPanic(t *testing.T) {
	resolver, _ := NewResolver("")
	service := New(nil, resolver)
	router := gin.New()
	router.Use(service.Observe(), gin.Recovery())
	router.GET("/api/fail/:id", func(c *gin.Context) { response.ReturnError(c, response.UNAUTHENTICATED, "not saved") })
	router.GET("/api/panic", func(c *gin.Context) { panic("test panic") })
	router.GET("/api/normal", func(c *gin.Context) { response.ReturnData(c, gin.H{"ok": true}) })
	router.GET(Prefix+"/ignore", func(c *gin.Context) { c.Status(503) })
	for _, path := range []string{"/api/fail/private-value?password=hidden", "/api/panic", "/api/normal", Prefix + "/ignore"} {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("X-Monitor-Session", testSession)
		router.ServeHTTP(httptest.NewRecorder(), req)
	}
	if len(service.queue) != 3 {
		t.Fatalf("want 3 monitored requests, got %d", len(service.queue))
	}
	first, second := <-service.queue, <-service.queue
	if first.BusinessCode != 401 || first.Path != "/api/fail/:id" || first.SessionID != testSession || second.HTTPStatus != 500 {
		t.Fatalf("incorrect observations: %+v %+v", first, second)
	}
	normal := <-service.queue
	if normal.Kind != "success" || normal.HTTPStatus != 200 || normal.DurationMS < 0 {
		t.Fatalf("normal request missing response time: %+v", normal)
	}
	for i := 0; i < cap(service.queue); i++ {
		service.enqueue(first)
	}
	start := time.Now()
	service.enqueue(first)
	if time.Since(start) > 100*time.Millisecond {
		t.Fatal("full telemetry queue blocked a business request")
	}
}

func monitorTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("MONITOR_TEST_DSN")
	if dsn == "" {
		t.Skip("MONITOR_TEST_DSN not configured")
	}
	root, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	rootSQL, err := root.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rootSQL.Close() })
	schema := fmt.Sprintf("monitor_%d", time.Now().UnixNano())
	if err := root.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Exec("DROP SCHEMA " + schema + " CASCADE").Error; err != nil {
			t.Error(err)
		}
	})
	db, err := gorm.Open(postgres.Open(dsn+" search_path="+schema), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	if err := db.AutoMigrate(&system.MonitorRequest{}, &system.MonitorSession{}); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestMonitorIngestionPresenceRetentionIntegration(t *testing.T) {
	db := monitorTestDB(t)
	resolver, _ := NewResolver("")
	service := New(func() *gorm.DB { return db }, resolver)
	router := gin.New()
	router.POST("/events", service.Events)
	router.POST("/heartbeat", service.Heartbeat)
	router.GET("/requests", service.ListRequests)
	router.GET("/sessions", service.ListSessions)
	call := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", "203.0.113.99")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	now := time.Now().Unix()
	event := clientEvent{EventID: testEvent, SessionID: testSession, CustomerID: 999, OccurredAt: now,
		Kind: "http", Path: "/api/v1/open/mobile/auth/login?password=secret", Page: "/login?token=secret",
		Method: "POST", HTTPStatus: 502, DurationMS: 100, TraceID: "test-request", CFRay: "abc-FRA"}
	payload, _ := json.Marshal(map[string]any{"events": []clientEvent{event}})
	for i := 0; i < 2; i++ {
		w := call("POST", "/events", string(payload))
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"code":200`) {
			t.Fatal(w.Body.String())
		}
	}
	var rows []system.MonitorRequest
	if err := db.Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].CustomerID != 0 || strings.Contains(rows[0].Path+rows[0].Page, "secret") ||
		rows[0].Source != "client" || rows[0].IPSource != "peer" {
		t.Fatalf("dedupe, auth or sanitization failed: %+v", rows)
	}
	event.EventID = "bad-id"
	payload, _ = json.Marshal(map[string]any{"events": []clientEvent{event}})
	if w := call("POST", "/events", string(payload)); !strings.Contains(w.Body.String(), `"code":400`) {
		t.Fatal(w.Body.String())
	}
	if w := call("POST", "/events", `{"events":[]}`); !strings.Contains(w.Body.String(), `"code":400`) {
		t.Fatal(w.Body.String())
	}

	base := system.MonitorRequest{IP: "203.0.113.2", Device: "test"}
	for _, beat := range []struct {
		at    int64
		front bool
	}{{now - 200, true}, {now - 170, false}, {now - 70, true}} {
		if err := service.touch(db, testSession, 0, beat.front, base, beat.at); err != nil {
			t.Fatal(err)
		}
	}
	var sessions []system.MonitorSession
	if err := db.Order("id").Find(&sessions).Error; err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 || sessions[0].OfflineAt != now-80 || sessions[0].BackgroundAt != now-170 ||
		sessions[1].OnlineAt != now-70 || sessions[1].ForegroundAt != now-70 {
		t.Fatalf("presence/resume wrong: %+v", sessions)
	}
	if err := service.touch(db, testSession, 0, true, base, now); err != nil {
		t.Fatal(err)
	}
	w := call("GET", "/sessions?state=online", "")
	if !strings.Contains(w.Body.String(), `"total":1`) {
		t.Fatal(w.Body.String())
	}
	w = call("GET", "/requests?source=client&kind=http", "")
	if !strings.Contains(w.Body.String(), `"total":1`) {
		t.Fatal(w.Body.String())
	}

	oldRequest := system.MonitorRequest{ReceivedAt: now - RetentionSeconds - 1, OccurredAt: now - RetentionSeconds - 1}
	oldSession := system.MonitorSession{SessionID: "old", OnlineAt: now - RetentionSeconds - 100, LastSeen: now - RetentionSeconds - 1}
	if err := db.Create(&oldRequest).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&oldSession).Error; err != nil {
		t.Fatal(err)
	}
	if err := Maintain(db, now+91); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.Model(&system.MonitorRequest{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("retention requests: %d %v", count, err)
	}
	if err := db.Order("id").Find(&sessions).Error; err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 || sessions[1].OfflineAt != now+90 {
		t.Fatalf("retention/offline: %+v", sessions)
	}
}

func TestMonitorReadRequiresAdministrator(t *testing.T) {
	router := gin.New()
	router.GET("/unauthenticated", middleware.TokenVerify, func(c *gin.Context) { t.Error("unauthenticated read permitted") })
	router.GET("/ordinary", func(c *gin.Context) { c.Set("user_id", uint(2)) }, middleware.SuperAdminVerify,
		func(c *gin.Context) { t.Error("ordinary administrator read permitted") })
	for path, want := range map[string]string{"/unauthenticated": `"code":401`, "/ordinary": `"code":403`} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if !strings.Contains(w.Body.String(), want) {
			t.Fatal(w.Body.String())
		}
	}
}

func TestMonitorIdentityAndConcurrentHeartbeatIntegration(t *testing.T) {
	db := monitorTestDB(t)
	if err := db.AutoMigrate(&system.Customer{}); err != nil {
		t.Fatal(err)
	}
	originalKey, originalExpiration := config.JWTKey, config.JWTExpiration
	t.Cleanup(func() { config.JWTKey = originalKey; config.JWTExpiration = originalExpiration })
	config.JWTKey, config.JWTExpiration = "monitor-isolated-test-key", time.Hour
	customer := system.Customer{Phone: "monitor-test", SessionVersion: 3}
	if err := db.Create(&customer).Error; err != nil {
		t.Fatal(err)
	}
	token, err := auth.CustomerJWTIssue(customer.ID, customer.Phone, 3)
	if err != nil {
		t.Fatal(err)
	}
	resolver, _ := NewResolver("")
	service := New(func() *gorm.DB { return db }, resolver)
	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = req
	if id, err := service.customer(c, db); err != nil || id != customer.ID {
		t.Fatalf("valid customer: %d %v", id, err)
	}
	if err := db.Model(&customer).Update("session_version", 4).Error; err != nil {
		t.Fatal(err)
	}
	if id, err := service.customer(c, db); err != nil || id != 0 {
		t.Fatalf("stale session identity trusted: %d %v", id, err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	now := time.Now().Unix()
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- service.touch(db, testSession, customer.ID, true, system.MonitorRequest{}, now)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var count int64
	if err := db.Model(&system.MonitorSession{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("concurrent beats created %d rows: %v", count, err)
	}
	if err := Maintain(db, now+89); err != nil {
		t.Fatal(err)
	}
	var row system.MonitorSession
	if err := db.First(&row).Error; err != nil || row.OfflineAt != 0 {
		t.Fatalf("premature offline: %+v %v", row, err)
	}
	if err := Maintain(db, now+90); err != nil {
		t.Fatal(err)
	}
	if err := db.First(&row).Error; err != nil || row.OfflineAt != now+90 {
		t.Fatalf("90-second boundary: %+v %v", row, err)
	}
}
