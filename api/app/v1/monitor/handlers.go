package monitor

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"api-server/api/auth"
	"api-server/api/response"
	"api-server/db/pgdb/system"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type clientEvent struct {
	EventID      string `json:"event_id"`
	SessionID    string `json:"session_id"`
	CustomerID   uint   `json:"customer_id"`
	OccurredAt   int64  `json:"occurred_at"`
	OccurredAtMS int64  `json:"occurred_at_ms"`
	Action       string `json:"action"`
	Kind         string `json:"kind"`
	Path         string `json:"path"`
	Page         string `json:"page"`
	Method       string `json:"method"`
	HTTPStatus   int    `json:"http_status"`
	BusinessCode int    `json:"business_code"`
	DurationMS   int64  `json:"duration_ms"`
	TraceID      string `json:"trace_id"`
	CFRay        string `json:"cf_ray"`
}

func (s *Service) customer(c *gin.Context, db *gorm.DB) (uint, error) {
	raw := strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ")
	if raw == "" {
		return 0, nil
	}
	claims, err := auth.CustomerJWTDecrypt(raw)
	if err != nil {
		return 0, nil
	}
	var customer system.Customer
	err = db.Select("id", "session_version").First(&customer, claims.CustomerID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if customer.SessionVersion != claims.SessionVersion {
		return 0, nil
	}
	return customer.ID, nil
}

func validEvent(event clientEvent, now int64) bool {
	if !uuidPattern.MatchString(event.EventID) || !uuidPattern.MatchString(event.SessionID) ||
		event.OccurredAt < now-RetentionSeconds || event.OccurredAt > now+300 ||
		event.DurationMS < 0 || event.DurationMS > 24*60*60*1000 ||
		event.HTTPStatus < 0 || event.HTTPStatus > 599 || event.BusinessCode < 0 || event.BusinessCode > 99999 {
		return false
	}
	switch event.Kind {
	case "behavior":
		_, known := behaviorLabels[event.Action]
		return known && event.OccurredAtMS/1000 == event.OccurredAt &&
			event.HTTPStatus == 0 && event.BusinessCode == 0 && event.DurationMS == 0
	case "success":
		return event.HTTPStatus >= 200 && event.HTTPStatus < 300 &&
			(event.BusinessCode == 0 || event.BusinessCode == 200) && event.DurationMS < SlowMS
	case "http":
		return event.HTTPStatus >= 300
	case "business":
		return event.BusinessCode != 0 && event.BusinessCode != 200
	case "slow":
		return event.DurationMS >= SlowMS
	case "timeout", "network", "protocol", "foreground", "background", "network_online", "network_offline":
		return true
	}
	return false
}

func (s *Service) Events(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16*1024)
	var input struct {
		Events []clientEvent `json:"events"`
	}
	if c.ShouldBindJSON(&input) != nil || len(input.Events) == 0 || len(input.Events) > 10 {
		invalid(c)
		return
	}
	now := time.Now().Unix()
	for _, event := range input.Events {
		if !validEvent(event, now) {
			invalid(c)
			return
		}
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
	defer cancel()
	db := s.db().WithContext(ctx)
	customer, err := s.customer(c, db)
	if err != nil {
		fail(c, err)
		return
	}
	rows := make([]system.MonitorRequest, 0, len(input.Events))
	for _, event := range input.Events {
		row := s.base(c)
		row.Source, row.Kind, row.EventID = "client", event.Kind, &event.EventID
		row.SessionID, row.OccurredAt = event.SessionID, event.OccurredAt
		if event.Kind == "behavior" {
			row.Action, row.OccurredAtMS = event.Action, event.OccurredAtMS
		}
		if event.CustomerID == customer {
			row.CustomerID = customer
		}
		row.Path, row.Page = SafePath(event.Path), clip(SafePath(event.Page), 100)
		switch event.Method {
		case "GET", "POST", "PUT", "DELETE", "PATCH", "HEAD", "OPTIONS":
			row.Method = event.Method
		}
		row.HTTPStatus, row.BusinessCode, row.DurationMS = event.HTTPStatus, event.BusinessCode, event.DurationMS
		row.TraceID, row.CFRay = validIdentifier(event.TraceID), validIdentifier(event.CFRay)
		rows = append(rows, row)
	}
	if err := db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "event_id"}}, DoNothing: true}).Create(&rows).Error; err != nil {
		fail(c, err)
		return
	}
	response.ReturnData(c, gin.H{"accepted": len(input.Events)})
}

func (s *Service) Heartbeat(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1024)
	var input struct {
		SessionID  string `json:"session_id"`
		Foreground *bool  `json:"foreground"`
	}
	if c.ShouldBindJSON(&input) != nil || !uuidPattern.MatchString(input.SessionID) || input.Foreground == nil {
		invalid(c)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
	defer cancel()
	db := s.db().WithContext(ctx)
	customer, err := s.customer(c, db)
	if err != nil {
		fail(c, err)
		return
	}
	base := s.base(c)
	now := time.Now().Unix()
	err = s.touch(db, input.SessionID, customer, *input.Foreground, base, now)
	if err != nil {
		fail(c, err)
		return
	}
	response.ReturnData(c, gin.H{"server_time": now})
}

func (s *Service) touch(db *gorm.DB, id string, customer uint, foreground bool, base system.MonitorRequest, now int64) error {
	return db.Transaction(func(tx *gorm.DB) error {
		// Serialize only the same random tab ID, including its first concurrent heartbeat.
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", id).Error; err != nil {
			return err
		}
		var row system.MonitorSession
		err := tx.Where("session_id = ? AND offline_at = 0", id).Order("id DESC").First(&row).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err == nil && (row.LastSeen <= now-OfflineSeconds || row.CustomerID != customer) {
			offline := now
			if row.LastSeen <= now-OfflineSeconds {
				offline = row.LastSeen + OfflineSeconds
			}
			if err := tx.Model(&row).Update("offline_at", offline).Error; err != nil {
				return err
			}
			row = system.MonitorSession{}
		}
		if row.ID == 0 {
			row = system.MonitorSession{SessionID: id, CustomerID: customer, OnlineAt: now}
		}
		if row.ID == 0 || row.Foreground != foreground {
			if foreground {
				row.ForegroundAt = now
			} else {
				row.BackgroundAt = now
			}
		}
		row.LastSeen, row.Foreground = now, foreground
		row.IP, row.PeerIP, row.IPSource = base.IP, base.PeerIP, base.IPSource
		row.Device, row.UserAgent = base.Device, base.UserAgent
		return tx.Save(&row).Error
	})
}

func queryRange(c *gin.Context) (int64, int64, int, int, bool) {
	now := time.Now().Unix()
	start, end, page, size := now-24*3600, now, 1, 20
	for _, entry := range []struct {
		key    string
		target *int64
	}{{"start", &start}, {"end", &end}} {
		if raw := c.Query(entry.key); raw != "" {
			value, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				return 0, 0, 0, 0, false
			}
			*entry.target = value
		}
	}
	for _, entry := range []struct {
		key    string
		target *int
	}{{"page", &page}, {"page_size", &size}} {
		if raw := c.Query(entry.key); raw != "" {
			value, err := strconv.Atoi(raw)
			if err != nil {
				return 0, 0, 0, 0, false
			}
			*entry.target = value
		}
	}
	return start, end, page, size, start >= now-RetentionSeconds && start <= end && end <= now+300 &&
		page >= 1 && page <= 10000 && size >= 1 && size <= 100
}

func (s *Service) ListRequests(c *gin.Context) {
	s.list(c, false)
}

func (s *Service) ListSessions(c *gin.Context) {
	s.list(c, true)
}

func (s *Service) list(c *gin.Context, sessions bool) {
	c.Header("Cache-Control", "no-store")
	start, end, page, size, ok := queryRange(c)
	if !ok {
		invalid(c)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	query := s.db().WithContext(ctx).Model(&system.MonitorRequest{}).Where("received_at BETWEEN ? AND ?", start, end)
	if sessions {
		query = s.db().WithContext(ctx).Model(&system.MonitorSession{}).Where("last_seen >= ? AND online_at <= ?", start, end)
	}
	for _, key := range []string{"ip", "session_id"} {
		if value := c.Query(key); value != "" {
			if len(value) > 45 {
				invalid(c)
				return
			}
			query = query.Where(key+" = ?", value)
		}
	}
	if raw := c.Query("customer_id"); raw != "" {
		id, err := strconv.ParseUint(raw, 10, 32)
		if err != nil {
			invalid(c)
			return
		}
		query = query.Where("customer_id = ?", id)
	}
	if !sessions {
		switch c.Query("category") {
		case "":
		case "success":
			query = query.Where("kind = ?", "success")
		case "slow":
			query = query.Where("kind = ?", "slow")
		case "error":
			query = query.Where("kind IN ?", []string{"http", "business", "timeout", "network", "protocol"})
		case "lifecycle":
			query = query.Where("kind IN ?", []string{"foreground", "background", "network_online", "network_offline"})
		case "behavior":
			query = query.Where("kind = ?", "behavior")
		default:
			invalid(c)
			return
		}
		for _, key := range []string{"kind", "source", "trace_id", "action"} {
			if value := c.Query(key); value != "" {
				if len(value) > 64 {
					invalid(c)
					return
				}
				query = query.Where(key+" = ?", value)
			}
		}
	}
	now := time.Now().Unix()
	if sessions && c.Query("state") != "" {
		switch c.Query("state") {
		case "online":
			query = query.Where("offline_at = 0 AND last_seen > ? AND foreground = true", now-OfflineSeconds)
		case "background":
			query = query.Where("offline_at = 0 AND last_seen > ? AND foreground = false", now-OfflineSeconds)
		case "offline":
			query = query.Where("offline_at > 0 OR last_seen <= ?", now-OfflineSeconds)
		default:
			invalid(c)
			return
		}
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		fail(c, err)
		return
	}
	if !sessions && (c.Query("category") == "behavior" || c.Query("kind") == "behavior") {
		query = query.Order("occurred_at DESC, occurred_at_ms DESC, id DESC")
	} else {
		query = query.Order("id DESC")
	}
	query = query.Offset((page - 1) * size).Limit(size)
	if sessions {
		rows := []system.MonitorSession{}
		if err := query.Find(&rows).Error; err != nil {
			fail(c, err)
			return
		}
		for i := range rows {
			if rows[i].OfflineAt == 0 && rows[i].LastSeen <= now-OfflineSeconds {
				rows[i].OfflineAt = rows[i].LastSeen + OfflineSeconds
			}
		}
		if err := annotateSessions(s.db().WithContext(ctx), rows, now); err != nil {
			fail(c, err)
			return
		}
		response.ReturnData(c, gin.H{"list": rows, "total": total, "server_time": now})
		return
	}
	rows := []system.MonitorRequest{}
	if err := query.Find(&rows).Error; err != nil {
		fail(c, err)
		return
	}
	if err := annotateRequests(s.db().WithContext(ctx), rows, now); err != nil {
		fail(c, err)
		return
	}
	response.ReturnData(c, gin.H{"list": rows, "total": total, "server_time": now})
}
