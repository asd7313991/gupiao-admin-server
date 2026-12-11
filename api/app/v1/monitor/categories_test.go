package monitor

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"api-server/db/pgdb/system"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func TestNormalEventValidation(t *testing.T) {
	now := time.Now().Unix()
	event := clientEvent{EventID: testEvent, SessionID: testSession, OccurredAt: now,
		Kind: "success", HTTPStatus: 200, BusinessCode: 200, DurationMS: 2999}
	if !validEvent(event, now) {
		t.Fatal("normal request with elapsed time rejected")
	}
	for _, invalid := range []clientEvent{
		{HTTPStatus: 502, BusinessCode: 200, DurationMS: 10},
		{HTTPStatus: 200, BusinessCode: 401, DurationMS: 10},
		{HTTPStatus: 200, BusinessCode: 200, DurationMS: 3000},
	} {
		changed := event
		changed.HTTPStatus, changed.BusinessCode, changed.DurationMS = invalid.HTTPStatus, invalid.BusinessCode, invalid.DurationMS
		if validEvent(changed, now) {
			t.Fatalf("misclassified normal request accepted: %+v", changed)
		}
	}
}

func TestRequestCategoryQueriesIntegration(t *testing.T) {
	db := monitorTestDB(t)
	now := time.Now().Unix()
	for _, kind := range []string{"success", "slow", "http", "business", "timeout", "network", "protocol",
		"foreground", "background", "network_online", "network_offline"} {
		if err := db.Create(&system.MonitorRequest{ReceivedAt: now, OccurredAt: now, Kind: kind,
			Source: "client", DurationMS: 123}).Error; err != nil {
			t.Fatal(err)
		}
	}
	resolver, _ := NewResolver("")
	service := New(func() *gorm.DB { return db }, resolver)
	router := gin.New()
	router.GET("/requests", service.ListRequests)
	for query, want := range map[string]int{
		"": 11, "?category=success": 1, "?category=slow": 1, "?category=error": 5,
		"?category=lifecycle": 4, "?category=error&kind=http": 1,
		"?category=success&kind=http": 0, "?category=success&source=server": 0,
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("GET", "/requests"+query, nil))
		var result struct {
			Code int `json:"code"`
			Data struct {
				List  []system.MonitorRequest `json:"list"`
				Total int                     `json:"total"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.Code != 200 || result.Data.Total != want || len(result.Data.List) != want {
			t.Fatalf("%s => %s, expected %d", query, w.Body.String(), want)
		}
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("GET", "/requests?category=invalid", nil))
	var result struct {
		Code int `json:"code"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.Code != 400 {
		t.Fatalf("invalid category not rejected: %s (%v)", w.Body.String(), err)
	}
}
