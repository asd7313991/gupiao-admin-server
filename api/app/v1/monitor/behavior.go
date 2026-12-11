package monitor

import (
	"api-server/db/pgdb/system"

	"gorm.io/gorm"
)

var behaviorLabels = map[string]string{
	"page.home": "进入首页", "page.market": "进入行情", "page.trade": "进入交易",
	"page.service": "进入客服页", "page.withdraw": "进入提现页", "page.recharge": "进入充值页",
	"page.finance_records": "查看资金记录", "page.security": "查看证券详情", "page.watchlist": "进入自选",
	"page.profile": "进入个人中心", "page.login": "进入登录页", "page.register": "进入注册页",
	"page.verification": "进入认证页", "page.settings": "进入账号设置", "page.news": "查看新闻",
	"page.notices": "查看通知", "page.rankings": "查看榜单", "page.content": "查看帮助或文章", "page.other": "进入其他页面",
	"control.click": "点击页面控件", "control.back": "点击返回", "control.refresh": "点击刷新",
	"control.retry": "点击重试", "control.search": "打开或关闭搜索",
	"trade.buy": "切换买入", "trade.sell": "切换卖出", "trade.positions": "查看持仓",
	"trade.orders": "查看委托", "trade.records": "查看交易记录", "trade.market_a": "切换A股",
	"trade.market_hk": "切换港股", "trade.market_order": "选择市价", "trade.limit_order": "选择限价",
	"trade.submit": "点击提交交易", "trade.cancel": "点击撤单", "trade.select_security": "选择交易证券",
	"trade.preview_position": "打开持仓预览", "service.open": "尝试打开客服",
	"service.opened": "App客服窗口已打开", "service.failed": "App客服打开失败",
	"withdraw.submit": "提交提现表单", "recharge.submit": "提交充值表单",
	"exchange.open": "打开资金互转", "exchange.submit": "提交兑换表单",
	"account.login": "提交登录表单", "account.register": "提交注册表单", "account.logout": "点击退出登录",
	"account.submit": "提交账号或认证表单", "watchlist.toggle": "操作自选", "form.submit": "提交页面表单",
	"market.board_a": "查看沪深京行情", "market.board_hk": "查看港股行情", "market.board_chinext": "查看创业板行情",
	"market.board_star": "查看科创板行情", "market.board_bj": "查看北交所行情",
	"market.rise": "查看涨幅榜", "market.fall": "查看跌幅榜", "market.volume": "按成交量查看",
	"market.turnover": "按换手率查看", "market.amount": "按成交额查看",
	"finance.records_in": "查看充值记录", "finance.records_out": "查看提现记录", "finance.records_flow": "查看资金流水",
	"control.next_page": "点击下一页", "control.previous_page": "点击上一页", "control.load_more": "点击加载更多",
	"trade.adjust_price": "调整委托价格", "trade.adjust_quantity": "调整交易数量", "trade.position_ratio": "选择仓位比例",
	"exchange.direction": "切换兑换方向", "exchange.all": "点击全部兑换",
}

type lastBehaviorRow struct {
	PeriodID  uint
	RequestID uint
	Offline   bool
}

// Re-evaluate by occurrence time, not upload order. A three-second leading allowance covers
// initial render before heartbeat arrival, without stealing events from an earlier period.
func lastBehaviors(db *gorm.DB, sessions []string, periodIDs []uint, now int64) ([]lastBehaviorRow, error) {
	rows := []lastBehaviorRow{}
	if len(sessions) == 0 && len(periodIDs) == 0 {
		return rows, nil
	}
	query := db.Table("monitor_sessions AS period").
		Select("period.id AS period_id, behavior.id AS request_id, (period.offline_at > 0 OR period.last_seen <= ?) AS offline", now-OfflineSeconds).
		Joins(`JOIN LATERAL (
			SELECT event.id FROM monitor_requests AS event
			WHERE event.session_id = period.session_id AND event.customer_id = period.customer_id
			AND event.kind = 'behavior' AND (
				event.occurred_at >= period.online_at OR (
					event.occurred_at >= period.online_at - 3
					AND NOT EXISTS (SELECT 1 FROM monitor_sessions AS previous_period
						WHERE previous_period.session_id = period.session_id
						AND previous_period.customer_id = period.customer_id AND previous_period.id < period.id
						AND previous_period.offline_at >= event.occurred_at)
				)
			)
			AND event.occurred_at <= CASE WHEN period.offline_at > 0 THEN period.offline_at
				WHEN period.last_seen <= ? THEN period.last_seen + ? ELSE ? END
			AND NOT EXISTS (SELECT 1 FROM monitor_sessions AS next_period
				WHERE next_period.session_id = period.session_id AND next_period.id > period.id
				AND next_period.customer_id = period.customer_id
				AND next_period.online_at <= event.occurred_at)
			ORDER BY event.occurred_at DESC, event.occurred_at_ms DESC, event.id DESC LIMIT 1
		) AS behavior ON true`, now-OfflineSeconds, OfflineSeconds, now+300)
	if len(periodIDs) > 0 {
		query = query.Where("period.id IN ?", periodIDs)
	} else {
		query = query.Where("period.session_id IN ?", sessions).
			Where("period.offline_at > 0 OR period.last_seen <= ?", now-OfflineSeconds)
	}
	err := query.Scan(&rows).Error
	return rows, err
}

func annotateRequests(db *gorm.DB, rows []system.MonitorRequest, now int64) error {
	sessionIDs := make([]string, 0)
	for i := range rows {
		rows[i].ActionLabel = behaviorLabels[rows[i].Action]
		if rows[i].Kind == "behavior" {
			sessionIDs = append(sessionIDs, rows[i].SessionID)
		}
	}
	last, err := lastBehaviors(db, sessionIDs, nil, now)
	if err != nil {
		return err
	}
	periodByRequest := make(map[uint]uint, len(last))
	for _, row := range last {
		periodByRequest[row.RequestID] = row.PeriodID
	}
	for i := range rows {
		if period, ok := periodByRequest[rows[i].ID]; ok {
			rows[i].LastBeforeOffline, rows[i].OfflineSessionID = true, period
		}
	}
	return nil
}

func annotateSessions(db *gorm.DB, rows []system.MonitorSession, now int64) error {
	ids := make([]uint, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	last, err := lastBehaviors(db, nil, ids, now)
	if err != nil {
		return err
	}
	requestIDs := make([]uint, 0, len(last))
	for _, row := range last {
		requestIDs = append(requestIDs, row.RequestID)
	}
	if len(requestIDs) == 0 {
		return nil
	}
	var events []system.MonitorRequest
	if err := db.Where("id IN ?", requestIDs).Find(&events).Error; err != nil {
		return err
	}
	byID := make(map[uint]system.MonitorRequest, len(events))
	for _, event := range events {
		event.ActionLabel = behaviorLabels[event.Action]
		byID[event.ID] = event
	}
	byPeriod := make(map[uint]lastBehaviorRow, len(last))
	for _, row := range last {
		byPeriod[row.PeriodID] = row
	}
	for i := range rows {
		if info, ok := byPeriod[rows[i].ID]; ok {
			event := byID[info.RequestID]
			event.LastBeforeOffline, event.OfflineSessionID = info.Offline, info.PeriodID
			rows[i].LastBehavior = &event
		}
	}
	return nil
}
