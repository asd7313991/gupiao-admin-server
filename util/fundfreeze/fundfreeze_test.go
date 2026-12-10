package fundfreeze

import (
	"math"
	"testing"
	"time"
)

func TestNextReleaseAtCalendarMidnight(t *testing.T) {
	for _, tc := range []struct{ at, want string }{
		{"2026-12-11T15:00:00+08:00", "2026-12-12T00:00:00+08:00"},
		{"2026-12-10T15:59:59Z", "2026-12-11T00:00:00+08:00"},
		{"2026-12-10T16:00:00Z", "2026-12-12T00:00:00+08:00"},
		{"2026-12-31T23:59:59+08:00", "2027-01-01T00:00:00+08:00"},
	} {
		at, err := time.Parse(time.RFC3339, tc.at)
		if err != nil {
			t.Fatal(err)
		}
		want, err := time.Parse(time.RFC3339, tc.want)
		if err != nil {
			t.Fatal(err)
		}
		if got := NextReleaseAt(at); got != want.Unix() {
			t.Fatalf("%s解冻时间错误：%s", tc.at, time.Unix(got, 0).In(beijing))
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
