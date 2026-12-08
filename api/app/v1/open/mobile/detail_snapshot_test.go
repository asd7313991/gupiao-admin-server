package mobile

import (
	"context"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"api-server/db/pgdb/system"
)

func detailSnapshotFixture() (system.StockSecurity, time.Time, []string) {
	now := time.Date(2026, 10, 27, 10, 10, 0, 0, time.FixedZone("UTC+8", 8*3600))
	item := system.StockSecurity{Code: "002384", Symbol: "002384.SZ", Name: "东山精密", Market: "A股", Exchange: "深交所",
		LastPrice: 999, Source: "eastmoney", QuoteAt: now.Add(-time.Hour).Unix()}
	fields := make([]string, 49)
	for i := range fields {
		fields[i] = "0"
	}
	fields[1], fields[2], fields[3], fields[4] = "东山精密", "002384", "107.55", "105.43"
	fields[5], fields[6], fields[30] = "108.59", "190600", "20261027100958"
	fields[31], fields[32], fields[33], fields[34] = "2.12", "2.01", "109.30", "107.00"
	fields[37], fields[38] = "206200", "1.25"
	return item, now, fields
}

func TestAStockDetailSnapshot(t *testing.T) {
	item, now, fields := detailSnapshotFixture()
	body := `v_sz002384="` + strings.Join(fields, "~") + `";`
	view, err := parseAStockDetailSnapshot(body, item, now)
	if err != nil {
		t.Fatal(err)
	}
	if !view.SnapshotValidated || view.LastPrice != 107.55 || view.PrevClose != 105.43 || view.ChangeRate != 2.01 ||
		view.Open != 108.59 || view.High != 109.30 || view.Low != 107 || view.Volume != 190600 || view.Amount != 2062000000 ||
		view.Source != "tencent" || view.QuoteAt != now.Add(-2*time.Second).Unix() || view.UpdatedAt != now.Unix() {
		t.Fatalf("必须使用完整同源快照而非数据库、日K或分时拼接：%+v", view)
	}
	if math.Abs((view.LastPrice-view.PrevClose)/view.PrevClose*100-view.ChangeRate) > .005 {
		t.Fatal("价格、昨收和涨幅不一致")
	}
}

func TestAStockDetailRejectsInvalidSnapshots(t *testing.T) {
	item, now, fields := detailSnapshotFixture()
	tests := []struct {
		name  string
		index int
		value string
	}{
		{"昨收错用旧日K", 4, "113.51"},
		{"涨幅不一致", 32, "-5.88"},
		{"涨跌额不一致", 31, "-5.96"},
		{"错误代码", 2, "002242"},
		{"时间过期", 30, "20261027090000"},
		{"时间超前", 30, "20261027101200"},
		{"价格非有限数", 3, "NaN"},
		{"最高无效", 33, "Infinity"},
		{"现价超出最高", 33, "107.50"},
		{"最低高于今开", 34, "108.60"},
		{"空昨收", 4, ""},
		{"负成交量", 6, "-1"},
		{"缺成交额", 37, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bad := append([]string(nil), fields...)
			bad[tt.index] = tt.value
			if _, err := parseAStockDetailSnapshot(`v_sz002384="`+strings.Join(bad, "~")+`";`, item, now); err == nil {
				t.Fatal("不得用零值或旧快照冒充有效行情")
			}
		})
	}
	body := `v_sz002384="` + strings.Join(fields, "~") + `";`
	for _, bad := range []string{body + body, `v_sh002384="` + strings.Join(fields, "~") + `";`, `v_sz002384="` + strings.Join(fields[:33], "~") + `";`} {
		if _, err := parseAStockDetailSnapshot(bad, item, now); err == nil {
			t.Fatal("重复、错误市场或缺少完整字段必须拒绝")
		}
	}
}

func TestAStockDetailNoTrades(t *testing.T) {
	item, now, fields := detailSnapshotFixture()
	fields[3], fields[4] = "105.43", "105.43"
	for _, i := range []int{5, 6, 31, 32, 33, 34, 37, 38} {
		fields[i] = "0"
	}
	view, err := parseAStockDetailSnapshot(`v_sz002384="`+strings.Join(fields, "~")+`";`, item, now)
	if err != nil {
		t.Fatal(err)
	}
	if view.Open != 0 || view.High != 0 || view.Low != 0 || view.LastPrice != view.PrevClose {
		t.Fatal("无成交时不能伪造开高低")
	}
}

func TestAStockOpeningAuctionDisplayReference(t *testing.T) {
	item, _, fields := detailSnapshotFixture()
	fields[3], fields[4], fields[31], fields[32] = "77.23", "80.58", "-3.35", "-4.16"
	for _, index := range []int{5, 6, 33, 34, 37, 38} {
		fields[index] = "0"
	}
	for _, clock := range []string{"09:15:00", "09:22:00", "09:24:59", "09:25:00", "09:29:59"} {
		t.Run(clock, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, "2026-12-07T"+clock+"+08:00")
			if err != nil {
				t.Fatal(err)
			}
			current := append([]string(nil), fields...)
			current[30] = now.Format("20060102150405")
			body := `v_sz002384="` + strings.Join(current, "~") + `";`
			view, err := parseAStockDisplayDetail(body, item, now)
			if err != nil || !view.AuctionReference || view.SnapshotValidated || view.CloseReferenceDate != "" ||
				view.LastPrice != 77.23 || view.PrevClose != 80.58 || view.ChangeRate != -4.16 ||
				view.Open != 0 || view.High != 0 || view.Low != 0 || view.Volume != 0 || view.Amount != 0 ||
				view.QuoteAt != now.Unix() || view.Source != "tencent" {
				t.Fatalf("竞价价应独立展示，不能冒充正式成交或拼接开高低：%+v %v", view, err)
			}
			if _, err := parseAStockDetailSnapshot(body, item, now); err == nil {
				t.Fatal("严格快照校验不得因展示参考而放宽")
			}
		})
	}
	now := time.Date(2026, 12, 7, 9, 22, 0, 0, time.FixedZone("UTC+8", 8*3600))
	fields[30] = "20261207092159"
	for _, tc := range []struct {
		name  string
		index int
		value string
	}{
		{"价格损坏", 3, "NaN"},
		{"涨幅错误", 32, "9.99"},
		{"昨收错误", 4, "81.00"},
		{"缺失成交额", 37, ""},
		{"时间未进入竞价", 30, "20261207091459"},
		{"旧交易日报价", 30, "20261204150000"},
		{"未来报价", 30, "20261207092230"},
		{"不完整开高低", 33, "77.23"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := append([]string(nil), fields...)
			bad[tc.index] = tc.value
			if _, err := parseAStockDisplayDetail(`v_sz002384="`+strings.Join(bad, "~")+`";`, item, now); err == nil {
				t.Fatal("竞价参考仍须拒绝无效、过期或不一致字段")
			}
		})
	}
	body := `v_sz002384="` + strings.Join(fields, "~") + `";`
	if _, err := parseAStockDisplayDetail(body+body, item, now); err == nil {
		t.Fatal("重复竞价报价必须拒绝")
	}
	if _, err := parseAStockDisplayDetail(body, item, now.Add(8*time.Minute)); err == nil {
		t.Fatal("09:30后不能继续以竞价参考绕过完整快照校验")
	}
	_, _, normal := detailSnapshotFixture()
	normal[30] = "20261207093000"
	view, err := parseAStockDisplayDetail(`v_sz002384="`+strings.Join(normal, "~")+`";`, item, now.Add(8*time.Minute))
	if err != nil || !view.SnapshotValidated || view.AuctionReference {
		t.Fatalf("正式成交快照就绪后应恢复正常展示：%+v %v", view, err)
	}
}

func TestAStockDisplayDetailPreopenReference(t *testing.T) {
	item, now, fields := detailSnapshotFixture()
	now = time.Date(now.Year(), now.Month(), now.Day(), 9, 14, 59, 0, now.Location())
	fields[3], fields[4], fields[30] = "0", "105.43", "20261027090000"
	body := `v_sz002384="` + strings.Join(fields, "~") + `";`
	view, err := parseAStockDisplayDetail(body, item, now)
	if err != nil || view.LastPrice != 105.43 || view.CloseReferenceDate != "2026-10-26" ||
		view.SnapshotValidated || view.Open != 0 || view.High != 0 || view.Low != 0 || view.Volume != 0 {
		t.Fatalf("盘前参考不能拼接旧开高低或冒充完整快照：%+v %v", view, err)
	}
	if _, err := parseAStockDetailSnapshot(body, item, now); err == nil {
		t.Fatal("严格快照解析仍应拒绝盘前不完整数据")
	}
	if _, err := parseAStockDisplayDetail(body, item, now.Add(time.Second)); err == nil {
		t.Fatal("9:15时不可继续返回盘前参考兜底")
	}
}

func TestLiveAStockDetailSnapshot(t *testing.T) {
	if os.Getenv("DETAIL_QUOTE_LIVE_TEST") != "1" {
		t.Skip("未启用公开行情只读验证")
	}
	item := system.StockSecurity{Code: "002384", Symbol: "002384.SZ", Name: "东山精密", Market: "A股", Exchange: "深交所"}
	body, err := fetchTencentQuoteBody(context.Background(), item)
	if err != nil {
		t.Fatal(err)
	}
	view, err := parseAStockDetailSnapshot(body, item, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("来源=%s 报价时间=%s 现价=%.2f 昨收=%.2f 涨幅=%.2f%% 今开=%.2f 最高=%.2f 最低=%.2f",
		view.Source, time.Unix(view.QuoteAt, 0).Format(time.RFC3339), view.LastPrice, view.PrevClose, view.ChangeRate, view.Open, view.High, view.Low)
}
