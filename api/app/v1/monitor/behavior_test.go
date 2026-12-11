package monitor

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"api-server/db/pgdb/system"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func TestBehaviorValidationAndIngestion(t *testing.T) {
	now := time.Now().Unix()
	event := clientEvent{EventID: testEvent, SessionID: testSession, OccurredAt: now,
		OccurredAtMS: now*1000 + 123, Kind: "behavior", Action: "withdraw.submit",
		Page: "/finance/securities-to-bank?pin=private"}
	if !validEvent(event, now) {
		t.Fatal("valid behavior rejected")
	}
	for _, mutate := range []func(*clientEvent){
		func(e *clientEvent) { e.Action = "arbitrary private text" },
		func(e *clientEvent) { e.OccurredAtMS = (now - 1) * 1000 },
		func(e *clientEvent) { e.HTTPStatus = 200 },
		func(e *clientEvent) { e.DurationMS = 5 },
	} {
		invalid := event
		mutate(&invalid)
		if validEvent(invalid, now) {
			t.Fatalf("invalid behavior accepted: %+v", invalid)
		}
	}
	db := monitorTestDB(t)
	resolver, _ := NewResolver("")
	service := New(func() *gorm.DB { return db }, resolver)
	router := gin.New()
	router.POST("/events", service.Events)
	payload, _ := json.Marshal(map[string]any{"events": []clientEvent{event}})
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest("POST", "/events", strings.NewReader(string(payload)))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if !strings.Contains(w.Body.String(), `"code":200`) {
			t.Fatal(w.Body.String())
		}
	}
	var rows []system.MonitorRequest
	if err := db.Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Action != event.Action || rows[0].OccurredAtMS != event.OccurredAtMS ||
		strings.Contains(rows[0].Page, "private") {
		t.Fatalf("behavior metadata not retained safely/deduplicated: %+v", rows)
	}
}

func TestLastBehaviorPeriodsAndDelayedUploads(t *testing.T) {
	db := monitorTestDB(t)
	now := time.Now().Unix()
	base := now - 1000
	periods := []system.MonitorSession{
		{SessionID: testSession, CustomerID: 7, OnlineAt: base, LastSeen: base + 10, OfflineAt: base + 100},
		{SessionID: testSession, CustomerID: 7, OnlineAt: base + 200, LastSeen: base + 200, OfflineAt: base + 290},
		{SessionID: testSession, CustomerID: 8, OnlineAt: base + 300, LastSeen: base + 300, OfflineAt: base + 350},
		{SessionID: testSession, CustomerID: 7, OnlineAt: base + 400, LastSeen: now, Foreground: true},
	}
	if err := db.Create(&periods).Error; err != nil {
		t.Fatal(err)
	}
	makeEvent := func(customer uint, seconds, millis int64, action string) system.MonitorRequest {
		return system.MonitorRequest{SessionID: testSession, CustomerID: customer, Kind: "behavior",
			Action: action, ReceivedAt: now, OccurredAt: seconds, OccurredAtMS: seconds*1000 + millis, Source: "client"}
	}
	events := []system.MonitorRequest{
		makeEvent(7, base+410, 0, "page.market"),
		makeEvent(7, base+250, 0, "trade.buy"),
		makeEvent(8, base+340, 0, "page.withdraw"),
		makeEvent(7, base+80, 903, "service.open"),
		makeEvent(7, base+80, 902, "page.service"), // Later upload, earlier action in the same second.
		makeEvent(7, base+340, 0, "page.profile"),  // Must not leak into customer 8's period.
	}
	for i := range events {
		if err := db.Create(&events[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	poll := makeEvent(7, base+95, 0, "")
	poll.Kind = "success"
	if err := db.Create(&poll).Error; err != nil {
		t.Fatal(err)
	}
	if err := annotateRequests(db, events, now); err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{false, true, true, true, false, false} {
		if events[i].LastBeforeOffline != want {
			t.Fatalf("event %d highlight=%v, want %v", i, events[i].LastBeforeOffline, want)
		}
	}
	if err := annotateSessions(db, periods, now); err != nil {
		t.Fatal(err)
	}
	for i, index := range []int{3, 1, 2, 0} {
		if periods[i].LastBehavior == nil || periods[i].LastBehavior.ID != events[index].ID ||
			periods[i].LastBehavior.LastBeforeOffline != (i < 3) {
			t.Fatalf("period %d last action incorrect: %+v", i, periods[i].LastBehavior)
		}
	}
	// Filtering to an older action must not promote it just because the true last action is hidden.
	filtered := []system.MonitorRequest{events[4]}
	if err := annotateRequests(db, filtered, now); err != nil {
		t.Fatal(err)
	}
	if filtered[0].LastBeforeOffline {
		t.Fatal("filtered/page-local action falsely promoted")
	}
	resolver, _ := NewResolver("")
	service := New(func() *gorm.DB { return db }, resolver)
	router := gin.New()
	router.GET("/requests", service.ListRequests)
	router.GET("/sessions", service.ListSessions)
	for path, check := range map[string]func([]byte){
		"/requests?category=behavior&action=service.open&page_size=1": func(body []byte) {
			var result struct {
				Data struct {
					List  []system.MonitorRequest
					Total int
				}
			}
			if err := json.Unmarshal(body, &result); err != nil {
				t.Fatal(err)
			}
			if result.Data.Total != 1 || len(result.Data.List) != 1 || !result.Data.List[0].LastBeforeOffline {
				t.Fatalf("filtered behavior response missing highlight: %s", body)
			}
		},
		"/sessions?page_size=1": func(body []byte) {
			var result struct {
				Data struct{ List []system.MonitorSession }
			}
			if err := json.Unmarshal(body, &result); err != nil {
				t.Fatal(err)
			}
			if len(result.Data.List) != 1 || result.Data.List[0].LastBehavior == nil ||
				result.Data.List[0].LastBehavior.LastBeforeOffline {
				t.Fatalf("online period missing unhighlighted latest behavior: %s", body)
			}
		},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		check(w.Body.Bytes())
	}
}

func TestBehaviorBeforeFirstHeartbeatAndExactOfflineBoundary(t *testing.T) {
	db := monitorTestDB(t)
	now := time.Now().Unix()
	period := system.MonitorSession{SessionID: testSession, OnlineAt: now - 91, LastSeen: now - 90}
	if err := db.Create(&period).Error; err != nil {
		t.Fatal(err)
	}
	event := system.MonitorRequest{SessionID: testSession, Kind: "behavior", Action: "page.market",
		ReceivedAt: now, OccurredAt: period.OnlineAt - 1, OccurredAtMS: (period.OnlineAt-1)*1000 + 999}
	if err := db.Create(&event).Error; err != nil {
		t.Fatal(err)
	}
	rows := []system.MonitorRequest{event}
	if err := annotateRequests(db, rows, now-1); err != nil {
		t.Fatal(err)
	}
	if rows[0].LastBeforeOffline {
		t.Fatal("89 seconds should still be online")
	}
	if err := annotateRequests(db, rows, now); err != nil {
		t.Fatal(err)
	}
	if !rows[0].LastBeforeOffline {
		t.Fatal("exactly 90 seconds should mark last recorded action, including first-page render before heartbeat arrival")
	}
}
