package system

type MonitorRequest struct {
	ID                uint    `json:"id" gorm:"primaryKey"`
	EventID           *string `json:"event_id" gorm:"size:36;uniqueIndex"`
	ReceivedAt        int64   `json:"received_at" gorm:"index;not null"`
	OccurredAt        int64   `json:"occurred_at" gorm:"index;not null;index:idx_monitor_behavior_window,priority:3"`
	OccurredAtMS      int64   `json:"occurred_at_ms" gorm:"not null;default:0"`
	Action            string  `json:"action" gorm:"size:48;not null;default:''"`
	ActionLabel       string  `json:"action_label" gorm:"-"`
	LastBeforeOffline bool    `json:"last_before_offline" gorm:"-"`
	OfflineSessionID  uint    `json:"offline_session_id" gorm:"-"`
	Source            string  `json:"source" gorm:"size:10;index"`
	Kind              string  `json:"kind" gorm:"size:20;index;index:idx_monitor_behavior_window,priority:2"`
	SessionID         string  `json:"session_id" gorm:"size:36;index;index:idx_monitor_behavior_window,priority:1"`
	CustomerID        uint    `json:"customer_id" gorm:"index"`
	IP                string  `json:"ip" gorm:"size:45;index"`
	PeerIP            string  `json:"peer_ip" gorm:"size:45"`
	IPSource          string  `json:"ip_source" gorm:"size:16"`
	Device            string  `json:"device" gorm:"size:180"`
	UserAgent         string  `json:"user_agent" gorm:"size:300"`
	Path              string  `json:"path" gorm:"size:200"`
	Page              string  `json:"page" gorm:"size:100"`
	Method            string  `json:"method" gorm:"size:10"`
	HTTPStatus        int     `json:"http_status"`
	BusinessCode      int     `json:"business_code"`
	DurationMS        int64   `json:"duration_ms"`
	TraceID           string  `json:"trace_id" gorm:"size:64;index"`
	CFRay             string  `json:"cf_ray" gorm:"size:64"`
}

type MonitorSession struct {
	ID           uint            `json:"id" gorm:"primaryKey"`
	SessionID    string          `json:"session_id" gorm:"size:36;index"`
	CustomerID   uint            `json:"customer_id" gorm:"index"`
	IP           string          `json:"ip" gorm:"size:45;index"`
	PeerIP       string          `json:"peer_ip" gorm:"size:45"`
	IPSource     string          `json:"ip_source" gorm:"size:16"`
	Device       string          `json:"device" gorm:"size:180"`
	UserAgent    string          `json:"user_agent" gorm:"size:300"`
	OnlineAt     int64           `json:"online_at" gorm:"index"`
	LastSeen     int64           `json:"last_seen" gorm:"index"`
	OfflineAt    int64           `json:"offline_at" gorm:"index"`
	Foreground   bool            `json:"foreground"`
	BackgroundAt int64           `json:"background_at"`
	ForegroundAt int64           `json:"foreground_at"`
	LastBehavior *MonitorRequest `json:"last_behavior" gorm:"-"`
}
