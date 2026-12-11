package monitor

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"api-server/api/response"
	"api-server/db/pgdb"
	"api-server/db/pgdb/system"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

const Prefix = "/api/v1/open/monitor"
const SlowMS int64 = 3000
const OfflineSeconds int64 = 90
const RetentionSeconds int64 = 30 * 24 * 60 * 60

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
var identifierPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
var androidModel = regexp.MustCompile(`Android [^;)]*;\s*(?:[a-z]{2}(?:[-_][A-Z]{2})?;\s*)?([^;)]+)`)
var staticSegments = func() map[string]bool {
	segments := strings.Fields("api v1 open mobile auth login register branding logo customer-service kf.html article news categories securities profile indices quote klines orderbook watchlist notices trade settings hong-kong orders limit-orders positions position-valuations holdings records login-password verification status material identity bank-card trade-password setup face start confirm finance summary withdrawals recharges exchange currency-exchange home market rankings dragon-tiger content help security buy sell password")
	result := make(map[string]bool, len(segments))
	for _, segment := range segments {
		result[segment] = true
	}
	return result
}()

func clip(value string, length int) string {
	value = strings.ToValidUTF8(value, "")
	if len(value) <= length {
		return value
	}
	value = value[:length]
	for !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	return value
}

func Device(ua string) string {
	osName, browser := "未知系统", "未知浏览器"
	switch {
	case strings.Contains(ua, "Android"):
		osName = "Android"
		if match := androidModel.FindStringSubmatch(ua); len(match) > 1 {
			osName += " " + strings.Split(match[1], " Build/")[0]
		}
	case strings.Contains(ua, "iPhone"):
		osName = "iPhone / iOS"
	case strings.Contains(ua, "iPad") || (strings.Contains(ua, "Macintosh") && strings.Contains(ua, "Mobile/")):
		osName = "iPad / iPadOS"
	case strings.Contains(ua, "Windows"):
		osName = "Windows"
	case strings.Contains(ua, "Macintosh"):
		osName = "macOS"
	case strings.Contains(ua, "Linux"):
		osName = "Linux"
	}
	switch {
	case strings.Contains(ua, "MicroMessenger/"):
		browser = "微信"
	case strings.Contains(ua, "Edg/"):
		browser = "Edge"
	case strings.Contains(ua, "Firefox/") || strings.Contains(ua, "FxiOS/"):
		browser = "Firefox"
	case strings.Contains(ua, "Chrome/") || strings.Contains(ua, "CriOS/"):
		browser = "Chrome"
	case strings.Contains(ua, "Safari/"):
		browser = "Safari"
	}
	return clip(osName+" · "+browser, 180)
}

// Paths never retain query values, IDs, symbols, filenames or arbitrary URL content.
func SafePath(raw string) string {
	path := strings.SplitN(strings.SplitN(raw, "?", 2)[0], "#", 2)[0]
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return "/:external"
	}
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if part != "" && !staticSegments[part] {
			parts[i] = ":value"
		}
	}
	return clip(strings.Join(parts, "/"), 200)
}

type Resolver struct{ trusted []netip.Prefix }

func NewResolver(raw string) (*Resolver, error) {
	r := &Resolver{}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		prefix, err := netip.ParsePrefix(entry)
		if err != nil {
			addr, addrErr := netip.ParseAddr(entry)
			if addrErr != nil {
				return nil, errors.New("MONITOR_TRUSTED_PROXIES contains invalid IP/CIDR")
			}
			prefix = netip.PrefixFrom(addr, addr.BitLen())
		}
		r.trusted = append(r.trusted, prefix)
	}
	return r, nil
}

func (r *Resolver) trusts(addr netip.Addr) bool {
	for _, prefix := range r.trusted {
		if prefix.Contains(addr.Unmap()) {
			return true
		}
	}
	return false
}

func (r *Resolver) IP(req *http.Request) (string, string, string) {
	host, _, err := net.SplitHostPort(req.RemoteAddr)
	if err != nil {
		host = req.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return "", "", "unknown"
	}
	peer = peer.Unmap()
	if !r.trusts(peer) {
		return peer.String(), peer.String(), "peer"
	}
	chain := strings.Split(req.Header.Get("X-Forwarded-For"), ",")
	for i := len(chain) - 1; i >= 0; i-- {
		addr, err := netip.ParseAddr(strings.TrimSpace(chain[i]))
		if err != nil {
			return peer.String(), peer.String(), "peer"
		}
		if !r.trusts(addr) || i == 0 {
			return addr.Unmap().String(), peer.String(), "forwarded"
		}
	}
	return peer.String(), peer.String(), "peer"
}

type Service struct {
	db               func() *gorm.DB
	resolver         *Resolver
	queue            chan system.MonitorRequest
	warnMu           sync.Mutex
	lastQueueWarning time.Time
}

func New(db func() *gorm.DB, resolver *Resolver) *Service {
	return &Service{db: db, resolver: resolver, queue: make(chan system.MonitorRequest, 1000)}
}

var defaultOnce sync.Once
var defaultService *Service

func Default() *Service {
	defaultOnce.Do(func() {
		resolver, err := NewResolver(os.Getenv("MONITOR_TRUSTED_PROXIES"))
		if err != nil {
			zap.L().Error("监控代理配置无效，仅记录直接连接IP", zap.Error(err))
			resolver, _ = NewResolver("")
		}
		defaultService = New(pgdb.GetClient, resolver)
		go defaultService.run()
	})
	return defaultService
}

func (s *Service) base(c *gin.Context) system.MonitorRequest {
	ip, peer, source := s.resolver.IP(c.Request)
	ua := clip(c.Request.UserAgent(), 300)
	session := c.GetHeader("X-Monitor-Session")
	if !uuidPattern.MatchString(session) {
		session = ""
	}
	return system.MonitorRequest{ReceivedAt: time.Now().Unix(), Source: "server",
		SessionID: session, CustomerID: c.GetUint("customer_id"), IP: ip, PeerIP: peer,
		IPSource: source, Device: Device(ua), UserAgent: ua}
}

func (s *Service) enqueue(row system.MonitorRequest) {
	select {
	case s.queue <- row:
	default:
		s.warnMu.Lock()
		defer s.warnMu.Unlock()
		if time.Since(s.lastQueueWarning) > time.Minute {
			s.lastQueueWarning = time.Now()
			zap.L().Error("监控队列已满，部分记录丢失；不阻塞业务请求")
		}
	}
}

func (s *Service) Observe() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		if !strings.HasPrefix(c.Request.URL.Path, "/api/") ||
			strings.HasPrefix(c.Request.URL.Path, Prefix+"/") ||
			strings.HasPrefix(c.Request.URL.Path, "/api/v1/private/admin/platform/monitor/") {
			return
		}
		duration := time.Since(start).Milliseconds()
		status, code := c.Writer.Status(), c.GetInt("monitor_business_code")
		kind := requestKind(status, code, duration)
		if kind == "" {
			return
		}
		row := s.base(c)
		row.OccurredAt, row.DurationMS = start.Unix(), duration
		row.Kind = kind
		row.Path = c.FullPath()
		if row.Path == "" {
			row.Path = "/:unmatched"
		}

		row.Path, row.Method = clip(row.Path, 200), clip(c.Request.Method, 10)
		row.HTTPStatus, row.BusinessCode = status, code
		row.TraceID = validIdentifier(c.GetString("X-Request-ID"))
		row.CFRay = validIdentifier(c.GetHeader("CF-Ray"))
		s.enqueue(row)
	}
}

func requestKind(status, code int, duration int64) string {
	if status >= 400 {
		return "http"
	}
	if code != 0 && code != 200 {
		return "business"
	}
	if duration >= SlowMS {
		return "slow"
	}
	return ""
}

func validIdentifier(value string) string {
	if identifierPattern.MatchString(value) {
		return value
	}
	return ""
}

func (s *Service) run() {
	tick := time.NewTicker(time.Second)
	cleanup := time.NewTicker(time.Minute)
	defer tick.Stop()
	defer cleanup.Stop()
	batch := make([]system.MonitorRequest, 0, 100)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		if err := s.db().WithContext(ctx).Create(&batch).Error; err != nil {
			zap.L().Error("监控批量写入失败，记录丢失；业务不受影响", zap.Int("count", len(batch)), zap.Error(err))
		}
		cancel()
		batch = make([]system.MonitorRequest, 0, 100)
	}
	for {
		select {
		case row := <-s.queue:
			batch = append(batch, row)
			if len(batch) >= 100 {
				flush()
			}
		case <-tick.C:
			flush()
		case now := <-cleanup.C:
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := Maintain(s.db().WithContext(ctx), now.Unix()); err != nil {
				zap.L().Error("监控离线标记或30天清理失败", zap.Error(err))
			}
			cancel()
		}
	}
}

func Maintain(db *gorm.DB, now int64) error {
	if err := db.Model(&system.MonitorSession{}).Where("offline_at = 0 AND last_seen <= ?", now-OfflineSeconds).
		Update("offline_at", gorm.Expr("last_seen + ?", OfflineSeconds)).Error; err != nil {
		return err
	}
	// Bounded batches prevent retention cleanup from monopolizing the database.
	for _, table := range []string{"monitor_requests", "monitor_sessions"} {
		field := "received_at"
		if table == "monitor_sessions" {
			field = "last_seen"
		}
		if err := db.Exec("DELETE FROM "+table+" WHERE id IN (SELECT id FROM "+table+" WHERE "+field+" < ? LIMIT 2000)",
			now-RetentionSeconds).Error; err != nil {
			return err
		}
	}
	return nil
}

func fail(c *gin.Context, err error) {
	zap.L().Error("访问监控操作失败", zap.Error(err))
	c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"code": 503, "message": "监控暂时不可用"})
}

func invalid(c *gin.Context) {
	response.ReturnError(c, response.INVALID_ARGUMENT, "监控参数无效")
}
