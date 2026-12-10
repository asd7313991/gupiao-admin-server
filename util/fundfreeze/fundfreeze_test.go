package fundfreeze

import (
	"math"
	"testing"
	"time"
)

func TestNextReleaseAtTradingMidnight(t *testing.T) {
	for _, tc := range []struct{ currency, at, want string }{
		{"CNY", "2026-12-11T15:00:00+08:00", "2026-12-14T00:00:00+08:00"},
		{"HKD", "2026-12-11T15:00:00+08:00", "2026-12-14T00:00:00+08:00"},
		{"CNY", "2026-12-10T15:59:59Z", "2026-12-11T00:00:00+08:00"},
		{"HKD", "2026-12-10T16:00:00Z", "2026-12-14T00:00:00+08:00"},
		{"CNY", "2026-02-16T11:00:00+08:00", "2026-02-24T00:00:00+08:00"},
		{"HKD", "2026-02-16T11:00:00+08:00", "2026-02-20T00:00:00+08:00"},
		{"CNY", "2026-04-02T11:00:00+08:00", "2026-04-03T00:00:00+08:00"},
		{"HKD", "2026-04-02T11:00:00+08:00", "2026-04-08T00:00:00+08:00"},
		{"CNY", "2026-10-01T11:00:00+08:00", "2026-10-08T00:00:00+08:00"},
		{"HKD", "2026-10-01T11:00:00+08:00", "2026-10-02T00:00:00+08:00"},
		{"HKD", "2026-12-23T11:00:00+08:00", "2026-12-24T00:00:00+08:00"},
		{"HKD", "2026-12-24T11:00:00+08:00", "2026-12-28T00:00:00+08:00"},
		{"HKD", "2026-12-31T11:00:00+08:00", "2027-01-04T00:00:00+08:00"},
	} {
		at, err := time.Parse(time.RFC3339, tc.at)
		if err != nil {
			t.Fatal(err)
		}
		want, err := time.Parse(time.RFC3339, tc.want)
		if err != nil {
			t.Fatal(err)
		}
		got, err := NextReleaseAt(at, tc.currency)
		if err != nil || got != want.Unix() {
			t.Fatalf("%s解冻时间错误：%s", tc.at, time.Unix(got, 0).In(beijing))
		}
	}
}

func TestNextReleaseAtRejectsUnknownCalendar(t *testing.T) {
	for _, tc := range []struct{ currency, at string }{
		{"CNY", "2026-12-31T11:00:00+08:00"},
		{"HKD", "2027-12-31T11:00:00+08:00"},
		{"USD", "2026-12-10T11:00:00+08:00"},
	} {
		at, err := time.Parse(time.RFC3339, tc.at)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := NextReleaseAt(at, tc.currency); err == nil {
			t.Fatalf("未维护的交易日历或无效币种不能猜测放行：%+v", tc)
		}
	}
}
func TestFreezeMoneyRejectsInvalidPrecision(t *testing.T) {
	for _, amount := range []float64{math.NaN(), math.Inf(1), 0.001, 1e15} {
		if _, err := cents(amount); err == nil {
			t.Fatalf("不应接受无效冻结金额%v", amount)
		}
	}
}

func TestSaleReleaseModeConfig(t *testing.T) {
	for _, tc := range []struct {
		config string
		want   ReleaseMode
	}{
		{`{}`, Anytime},
		{`{"recharge":{"sameDaySellWithdraw":true}}`, Calendar},
		{`{"recharge":{"sameDaySellWithdraw":false}}`, Anytime},
		{`{"recharge":{"sameDaySellWithdraw":true,"saleFundsReleaseMode":"anytime"}}`, Anytime},
		{`{"recharge":{"sameDaySellWithdraw":false,"saleFundsReleaseMode":"weekdays"}}`, Weekdays},
		{`{"recharge":{"saleFundsReleaseMode":"calendar"}}`, Calendar},
	} {
		got, err := ParseSaleReleaseMode(tc.config)
		if err != nil || got != tc.want {
			t.Fatalf("%s解析结果错误：%s，%v", tc.config, got, err)
		}
	}
	for _, config := range []string{
		`{"recharge":{"saleFundsReleaseMode":"bad"}}`,
		`{"recharge":{"saleFundsReleaseMode":null}}`,
		`{"recharge":{"saleFundsReleaseMode":1}}`,
		`{"recharge":{"saleFundsReleaseMode":""}}`,
	} {
		if _, err := ParseSaleReleaseMode(config); err == nil {
			t.Fatalf("非法提现方式不能默认放行：%s", config)
		}
	}
	if mode, err := parseReleaseMode(`{"recharge":{"sameDaySellWithdraw":false}}`, true); err != nil || mode != Calendar {
		t.Fatal("旧开关关闭不应提前释放历史交收冻结", mode, err)
	}
}

func TestReleaseAtForModes(t *testing.T) {
	at, err := time.Parse(time.RFC3339, "2026-09-30T11:00:00+08:00")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode           ReleaseMode
		currency, want string
	}{
		{Anytime, "CNY", "2026-09-30T11:00:00+08:00"},
		{Weekdays, "CNY", "2026-10-01T00:00:00+08:00"},
		{Weekdays, "HKD", "2026-10-01T00:00:00+08:00"},
		{Calendar, "CNY", "2026-10-08T00:00:00+08:00"},
		{Calendar, "HKD", "2026-10-02T00:00:00+08:00"},
	} {
		want, err := time.Parse(time.RFC3339, tc.want)
		if err != nil {
			t.Fatal(err)
		}
		got, err := ReleaseAtFor(tc.mode, at, tc.currency)
		if err != nil || got != want.Unix() {
			t.Fatalf("模式%s %s到期错误：%d，%v", tc.mode, tc.currency, got, err)
		}
	}
	friday, err := time.Parse(time.RFC3339, "2026-12-11T11:00:00+08:00")
	if err != nil {
		t.Fatal(err)
	}
	monday, err := time.Parse(time.RFC3339, "2026-12-14T00:00:00+08:00")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ReleaseAtFor(Weekdays, friday, "CNY"); err != nil || got != monday.Unix() {
		t.Fatal("工作日模式周五必须等到周一", got, err)
	}
}
