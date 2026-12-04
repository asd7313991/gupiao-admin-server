package positionquote

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"api-server/util/hkquote"
)

func TestLatestHongKongPositionsSelectPerSecurity(t *testing.T) {
	now := clock("2026-10-23 11:20:00")
	for _, tc := range []struct {
		name, tencentTime, eastmoneyTime, source string
		price                                    float64
		wantError                                bool
	}{
		{"东方财富较新", "2026/10/23 11:18:00", "2026-10-23 11:19:00", "eastmoney", 3.2, false},
		{"腾讯较新", "2026/10/23 11:19:00", "2026-10-23 11:18:00", "tencent", 3.1, false},
		{"同时间优先东方财富", "2026/10/23 11:19:00", "2026-10-23 11:19:00", "eastmoney", 3.2, false},
		{"腾讯过期用东方财富", "2026/10/21 16:00:00", "2026-10-23 11:19:00", "eastmoney", 3.2, false},
		{"东方财富过期用腾讯", "2026/10/23 11:19:00", "2026-10-21 16:00:00", "tencent", 3.1, false},
		{"主备都过期", "2026/10/21 16:00:00", "2026-10-21 16:00:00", "", 0, true},
		{"未来时间不能覆盖腾讯", "2026/10/23 11:19:00", "2026-10-23 11:21:01", "tencent", 3.1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				if request.URL.Path == "/tencent" {
					fmt.Fprint(w, fixture("hk09889", "09889", "3.1", tc.tencentTime))
					return
				}
				json.NewEncoder(w).Encode(map[string]any{"rc": 0, "data": map[string]any{"diff": []map[string]any{
					{"f12": "09889", "f13": 116, "f2": 3.2, "f3": 1, "f5": 100, "f6": 320, "f124": clock(tc.eastmoneyTime).Unix()},
				}}})
			}))
			defer server.Close()
			quotes, err := FetchLatest(context.Background(), server.Client(), server.URL+"/tencent?q=", server.URL+"/eastmoney", []string{"09889.HK", "09889.HK"}, now)
			if tc.wantError {
				if err == nil || quotes != nil {
					t.Fatalf("旧价不能作为成功估值：%v，%v", quotes, err)
				}
				return
			}
			if err != nil || len(quotes) != 1 || quotes["09889.HK"].Price != tc.price || quotes["09889.HK"].Source != tc.source {
				t.Fatalf("主备来源选择错误：%+v，%v", quotes, err)
			}
		})
	}
}

func TestLatestHongKongCombinesValidQuotesWithoutPartialValuation(t *testing.T) {
	now := clock("2026-10-23 11:20:00")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/tencent" {
			fmt.Fprint(w, fixture("hk00700", "00700", "500", "2026/10/23 11:19:00")+
				fixture("hk09889", "09889", "123.17", "2026/10/21 16:00:00"))
			return
		}
		fmt.Fprintf(w, `{"rc":0,"data":{"diff":[{"f12":"09889","f13":116,"f2":3.2,"f3":1,"f5":100,"f6":320,"f124":%d}]}}`, clock("2026-10-23 11:19:00").Unix())
	}))
	defer server.Close()
	quotes, err := FetchLatest(context.Background(), server.Client(), server.URL+"/tencent?q=", server.URL+"/eastmoney", []string{"00700.HK", "09889.HK"}, now)
	if err != nil || quotes["00700.HK"].Price != 500 || quotes["09889.HK"].Price != 3.2 {
		t.Fatalf("每只持仓应独立使用通过校验的源：%v，%v", quotes, err)
	}
	quotes, err = FetchLatest(context.Background(), server.Client(), server.URL+"/tencent?q=", server.URL+"/eastmoney", []string{"00700.HK", "09889.HK", "00005.HK"}, now)
	if err == nil || quotes != nil {
		t.Fatal("任一持仓没有有效报价时，不得返回部分资产估值")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if quotes, err := FetchLatest(ctx, server.Client(), server.URL+"/tencent?q=", server.URL+"/eastmoney", []string{"00700.HK"}, now); err == nil || quotes != nil {
		t.Fatal("取消请求不能返回旧估值")
	}
}

func TestLatestHongKongRecoversFromProviderFailure(t *testing.T) {
	for _, broken := range []string{"/tencent", "/eastmoney"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
			if request.URL.Path == broken {
				http.Error(w, "unavailable", http.StatusBadGateway)
			} else if strings.HasPrefix(request.URL.Path, "/tencent") {
				fmt.Fprint(w, fixture("hk09889", "09889", "3.1", "2026/10/23 11:19:00"))
			} else {
				fmt.Fprintf(w, `{"rc":0,"data":{"diff":[{"f12":"09889","f13":116,"f2":3.2,"f3":1,"f5":100,"f6":320,"f124":%d}]}}`, clock("2026-10-23 11:19:00").Unix())
			}
		}))
		quotes, err := FetchLatest(context.Background(), server.Client(), server.URL+"/tencent?q=", server.URL+"/eastmoney", []string{"09889.HK"}, clock("2026-10-23 11:20:00"))
		server.Close()
		if err != nil || len(quotes) != 1 {
			t.Fatalf("单源故障应使用另一有效来源：%v，%v", quotes, err)
		}
	}
}

func TestLiveHongKongValuation(t *testing.T) {
	if os.Getenv("POSITION_QUOTE_LIVE_TEST") != "1" {
		t.Skip("设置 POSITION_QUOTE_LIVE_TEST=1 后只读验证公开港股估值")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	quotes, err := FetchLatest(ctx, &http.Client{Timeout: 8 * time.Second}, "https://qt.gtimg.cn/q=", hkquote.EastmoneyURL, []string{"00700.HK", "09889.HK"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for symbol, quote := range quotes {
		t.Logf("%s：价格%.3f，原始报价时间%d，来源%s", symbol, quote.Price, quote.At, quote.Source)
	}
}

func TestLatestAStockSelectsValidSourceWithoutOldPriceFallback(t *testing.T) {
	now := clock("2026-10-23 11:20:00")
	for _, tc := range []struct {
		name, broken, tencentAt, eastmoneyAt, source string
		price                                        float64
	}{
		{"东方财富较新", "", "20261023111800", "2026-10-23 11:19:00", "eastmoney", 112.3},
		{"腾讯较新", "", "20261023111900", "2026-10-23 11:18:00", "tencent", 112.2},
		{"腾讯故障", "/tencent", "20261023111900", "2026-10-23 11:19:00", "eastmoney", 112.3},
		{"东方财富故障", "/eastmoney", "20261023111900", "2026-10-23 11:19:00", "tencent", 112.2},
		{"腾讯过期", "", "20261023094646", "2026-10-23 11:19:00", "eastmoney", 112.3},
		{"两源均过期", "", "20261023094646", "2026-10-23 09:46:46", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == tc.broken {
					http.Error(w, "unavailable", http.StatusBadGateway)
				} else if r.URL.Path == "/tencent" {
					fmt.Fprint(w, fixture("sz002384", "002384", "112.2", tc.tencentAt))
				} else {
					fmt.Fprintf(w, `{"rc":0,"data":{"diff":[{"f12":"002384","f13":0,"f2":112.3,"f3":0,"f5":100,"f6":11230,"f124":%d}]}}`, clock(tc.eastmoneyAt).Unix())
				}

			}))
			defer server.Close()
			quotes, err := FetchLatest(context.Background(), server.Client(), server.URL+"/tencent?q=", server.URL+"/eastmoney", []string{"002384.SZ"}, now)
			if tc.source == "" {
				if err == nil || quotes != nil {
					t.Fatal("主备都过期时仍须拒绝成交及完整估值")
				}
			} else if err != nil || quotes["002384.SZ"].Price != tc.price || quotes["002384.SZ"].Source != tc.source {
				t.Fatalf("A股主备切换错误：%v，%v", quotes, err)
			}
		})
	}
}

func TestPreopenReference(t *testing.T) {
	for _, tc := range []struct {
		name, now, at, price, previous, date string
		valid                                bool
	}{
		{"昨日收盘取现价而非前日收盘", "2026-10-23 09:14:59", "20261022150000", "105.43", "99", "2026-10-22", true},
		{"今日盘前重置取昨收", "2026-10-23 09:14:59", "20261023090000", "0", "105.43", "2026-10-22", true},
		{"周一显示周五", "2026-10-26 09:00:00", "20261023150000", "105.43", "99", "2026-10-23", true},
		{"国庆后显示节前收盘", "2026-10-08 09:00:00", "20260930150000", "105.43", "99", "2026-09-30", true},
		{"915截止", "2026-10-23 09:15:00", "20261023090000", "0", "105.43", "", false},
		{"盘中不兜底", "2026-10-23 10:00:00", "20261023090000", "0", "105.43", "", false},
		{"不是最终收盘", "2026-10-23 09:00:00", "20261022145959", "105.43", "99", "", false},
		{"不能多退一个交易日", "2026-10-23 09:00:00", "20261021150000", "105.43", "99", "", false},
		{"不能接受未来时间", "2026-10-23 09:00:00", "20261023090100", "0", "105.43", "", false},
		{"无昨收不能补零", "2026-10-23 09:00:00", "20261023085900", "0", "0", "", false},
		{"无效昨收", "2026-10-23 09:00:00", "20261023085900", "0", "NaN", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields := make([]string, 33)
			fields[2], fields[3], fields[4], fields[30] = "002384", tc.price, tc.previous, tc.at
			body := `v_sz002384="` + strings.Join(fields, "~") + `";`
			quote, err := PreopenReference(body, "002384.SZ", clock(tc.now))
			if (err == nil) != tc.valid {
				t.Fatalf("quote=%+v err=%v", quote, err)
			}
			if tc.valid && (quote.Price != 105.43 || quote.CloseReferenceDate != tc.date ||
				quote.Source != "tencent" || quote.At <= 0) {
				t.Fatalf("收盘价格、日期和来源不一致：%+v", quote)
			}
			for _, bad := range []string{body + body, strings.Replace(body, "~002384~", "~002385~", 1)} {
				if _, err := PreopenReference(bad, "002384.SZ", clock(tc.now)); err == nil {
					t.Fatal("重复或错误股票的收盘数据不能展示")
				}
			}
		})
	}
}

func TestDisplayPreopenReferenceDoesNotChangeTradingQuotes(t *testing.T) {
	fields := make([]string, 33)
	fields[2], fields[3], fields[4], fields[30] = "002384", "0", "105.43", "20261023090000"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tencent" {
			fmt.Fprint(w, `v_sz002384="`+strings.Join(fields, "~")+`";`)
			return
		}
		fmt.Fprint(w, `{"rc":0,"data":{"diff":[]}}`)
	}))
	defer server.Close()
	symbols := []string{"002384.SZ"}
	now := clock("2026-10-23 09:14:59")
	quotes, err := FetchDisplayLatest(context.Background(), server.Client(), server.URL+"/tencent?q=", server.URL+"/eastmoney", symbols, now)
	if err != nil || quotes["002384.SZ"].Price != 105.43 || quotes["002384.SZ"].CloseReferenceDate != "2026-10-22" {
		t.Fatalf("盘前展示应有明确收盘参考：%+v %v", quotes, err)
	}
	if _, err := FetchLatest(context.Background(), server.Client(), server.URL+"/tencent?q=", server.URL+"/eastmoney", symbols, now); err == nil {
		t.Fatal("只读参考兜底不得扩展到成交和风控行情")
	}
	if _, err := FetchDisplayLatest(context.Background(), server.Client(), server.URL+"/tencent?q=", server.URL+"/eastmoney", symbols, clock("2026-10-23 09:15:00")); err == nil {
		t.Fatal("9:15起不得继续使用盘前参考兜底")
	}
	if _, err := PreopenReference("", "00700.HK", now); err == nil {
		t.Fatal("港股不能套用A股收盘参考")
	}
}
