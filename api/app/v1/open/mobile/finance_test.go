package mobile

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	adminfinance "api-server/api/app/v1/private/admin/platform/finance"
	"api-server/config"
	"api-server/db/pgdb"
	"api-server/db/pgdb/system"
	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestWithdrawalFreezeIntegration(t *testing.T) {
	dsn := os.Getenv("WITHDRAWAL_FREEZE_TEST_DSN")
	if dsn == "" {
		t.Skip("未配置独立提现冻结测试数据库")
	}
	root, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	rootSQL, err := root.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer rootSQL.Close()
	schema := fmt.Sprintf("withdrawal_freeze_%d", time.Now().UnixNano())
	if err := root.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := root.Exec("DROP SCHEMA " + schema + " CASCADE").Error; err != nil {
			t.Error(err)
		}
	}()
	config.PgsqlDSN = dsn + " search_path=" + schema
	db := pgdb.GetClient()
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	if err := db.AutoMigrate(&system.Customer{}, &system.FinanceWithdrawal{}, &system.CustomerSaleFreeze{}, &system.CustomerFundRecord{}, &system.AdminSound{}, &system.AppSystemSetting{}); err != nil {
		t.Fatal(err)
	}
	setting := system.AppSystemSetting{Config: `{"recharge":{"withdrawStart":"09:00:00","withdrawEnd":"16:00:00"}}`}
	if err := db.Create(&setting).Error; err != nil {
		t.Fatal(err)
	}
	password, err := system.HashPassword("123456")
	if err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))
	sequence := 0
	customer := func() system.Customer {
		sequence++
		row := system.Customer{Phone: fmt.Sprintf("withdrawal-%d", sequence), Balance: 1000, FrozenBalance: 30, HKDBalance: 800, HKDFrozenBalance: 40,
			Verified: 1, FundStatus: 1, Status: 1, BankName: "测试银行", BankCard: "6222000000000000", TradePassword: password}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		return row
	}
	read := func(id uint) system.Customer {
		var row system.Customer
		if err := db.First(&row, id).Error; err != nil {
			t.Fatal(err)
		}
		return row
	}
	call := func(id uint, body string, at time.Time, admin bool) int {
		recorder := httptest.NewRecorder()
		context, _ := gin.CreateTestContext(recorder)
		context.Set("customer_id", id)
		context.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		context.Request.Header.Set("Content-Type", "application/json")
		if admin {
			adminfinance.SaveWithdrawal(context)
		} else {
			requestWithdrawalAt(context, at)
		}
		var response struct {
			Code int `json:"code"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			return 0
		}
		return response.Code
	}
	t.Run("客户申请立即冻结审核通过不再扣可用余额", func(t *testing.T) {
		row := customer()
		if code := call(row.ID, `{"amount":200,"trade_pin":"123456"}`, now, false); code != 200 {
			t.Fatalf("申请失败：%d", code)
		}
		after := read(row.ID)
		if after.Balance != 800 || after.FrozenBalance != 230 || after.HKDBalance != 800 || after.HKDFrozenBalance != 40 {
			t.Fatalf("申请资金错误：%+v", after)
		}
		var withdrawal system.FinanceWithdrawal
		if err := db.Where("customer_id = ?", row.ID).First(&withdrawal).Error; err != nil {
			t.Fatal(err)
		}
		if withdrawal.FrozenAmount != 200 {
			t.Fatal("必须保存申请的实际冻结金额")
		}
		body := fmt.Sprintf(`{"id":%d,"amount":200,"currency":"CNY","status":1}`, withdrawal.ID)
		if code := call(0, body, now, true); code != 200 {
			t.Fatalf("审核失败：%d", code)
		}
		after = read(row.ID)
		if after.Balance != 800 || after.FrozenBalance != 30 {
			t.Fatalf("审核不得再次扣可用资金：%+v", after)
		}
		if code := call(0, body, now, true); code == 200 {
			t.Fatal("不能重复审核扣款")
		}
	})
	t.Run("后台港币提现拒绝原额退回且保护其他冻结", func(t *testing.T) {
		row := customer()
		if code := call(0, fmt.Sprintf(`{"customer_phone":%q,"amount":200,"currency":"HKD"}`, row.Phone), now, true); code != 200 {
			t.Fatalf("港币申请失败：%d", code)
		}
		after := read(row.ID)
		if after.HKDBalance != 600 || after.HKDFrozenBalance != 240 || after.Balance != 1000 || after.FrozenBalance != 30 {
			t.Fatalf("港币申请错误：%+v", after)
		}
		var withdrawal system.FinanceWithdrawal
		if err := db.Where("customer_id = ?", row.ID).First(&withdrawal).Error; err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf(`{"id":%d,"amount":200,"currency":"HKD","status":3,"failure_reason":"退回"}`, withdrawal.ID)
		if code := call(0, body, now, true); code != 200 {
			t.Fatalf("拒绝失败：%d", code)
		}
		after = read(row.ID)
		if after.Balance != row.Balance || after.FrozenBalance != row.FrozenBalance || after.HKDBalance != row.HKDBalance || after.HKDFrozenBalance != row.HKDFrozenBalance {
			t.Fatalf("拒绝必须原额退回：%+v", after)
		}
	})
	t.Run("并发申请不超额冻结", func(t *testing.T) {
		row := customer()
		var wg sync.WaitGroup
		results := make(chan int, 2)
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() { defer wg.Done(); results <- call(row.ID, `{"amount":700,"trade_pin":"123456"}`, now, false) }()
		}
		wg.Wait()
		close(results)
		successes := 0
		for code := range results {
			if code == 200 {
				successes++
			}
		}
		after := read(row.ID)
		if successes != 1 || after.Balance != 300 || after.FrozenBalance != 730 {
			t.Fatalf("并发申请超扣：成功%d次，%+v", successes, after)
		}
	})
	t.Run("时段外和声音写入失败均不留冻结", func(t *testing.T) {
		row := customer()
		if code := call(row.ID, `{"amount":200,"trade_pin":"123456"}`, now.Add(8*time.Hour), false); code == 200 {
			t.Fatal("时段外不能申请")
		}
		if err := db.Exec("ALTER TABLE admin_sounds ADD CONSTRAINT reject_freeze_sound CHECK (false) NOT VALID").Error; err != nil {
			t.Fatal(err)
		}
		code := call(row.ID, `{"amount":200,"trade_pin":"123456"}`, now, false)
		if err := db.Exec("ALTER TABLE admin_sounds DROP CONSTRAINT reject_freeze_sound").Error; err != nil {
			t.Fatal(err)
		}
		after := read(row.ID)
		var count int64
		if err := db.Model(&system.FinanceWithdrawal{}).Where("customer_id = ?", row.ID).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if code == 200 || count != 0 || after.Balance != row.Balance || after.FrozenBalance != row.FrozenBalance {
			t.Fatalf("失败未整体回滚：code=%d count=%d %+v", code, count, after)
		}
	})
	t.Run("历史未冻结申请和旧冻结申请保留原审核流程", func(t *testing.T) {
		for _, legacyFrozen := range []bool{false, true} {
			row := customer()
			requestID, status := "WNF-history-"+row.Phone, 1
			if legacyFrozen {
				requestID, status = "W-history-"+row.Phone, 3
				if err := db.Model(&row).Updates(map[string]any{"balance": 800, "frozen_balance": 230}).Error; err != nil {
					t.Fatal(err)
				}
			}
			withdrawal := system.FinanceWithdrawal{CustomerID: row.ID, RequestID: requestID, Amount: 200, Currency: "CNY", Status: 2}
			if err := db.Create(&withdrawal).Error; err != nil {
				t.Fatal(err)
			}
			body := fmt.Sprintf(`{"id":%d,"amount":200,"currency":"CNY","status":%d,"failure_reason":"退回"}`, withdrawal.ID, status)
			if code := call(0, body, now, true); code != 200 {
				t.Fatalf("历史申请审核失败：%d", code)
			}
			after := read(row.ID)
			wantBalance := float64(800)
			if legacyFrozen {
				wantBalance = 1000
			}
			if after.Balance != wantBalance || after.FrozenBalance != 30 {
				t.Fatalf("历史申请不得重复扣冻或退回：%+v", after)
			}
		}
	})
	t.Run("资金摘要补解冻到期卖出款且不重复释放", func(t *testing.T) {
		row := customer()
		if err := db.Model(&row).Update("frozen_balance", 230).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&system.CustomerSaleFreeze{CustomerID: row.ID, Currency: "CNY", Symbol: "summary.SZ", Amount: 200, ReleaseAt: time.Now().Add(-time.Hour).Unix()}).Error; err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			recorder := httptest.NewRecorder()
			context, _ := gin.CreateTestContext(recorder)
			context.Set("customer_id", row.ID)
			context.Request = httptest.NewRequest(http.MethodGet, "/", nil)
			FinanceSummary(context)
			var result struct {
				Code int `json:"code"`
				Data struct {
					Balance float64 `json:"balance"`
					Frozen  float64 `json:"frozen_balance"`
				} `json:"data"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || result.Code != 200 || result.Data.Balance != 1200 || result.Data.Frozen != 30 {
				t.Fatalf("摘要应返回补解冻后的实时资金：%s，%v", recorder.Body.String(), err)
			}
		}
		after := read(row.ID)
		if after.HKDBalance != 800 || after.HKDFrozenBalance != 40 {
			t.Fatalf("摘要不能改动其他币种：%+v", after)
		}
	})
}

func TestTransferAmountLimits(t *testing.T) {
	for _, tc := range []struct {
		name    string
		maximum float64
		amount  string
		pin     string
		allowed bool
		hint    string
	}{
		{"提现超过原500万上限", maxWithdrawalAmount, "5000000.01", "123456", true, ""},
		{"提现恰好5000万", maxWithdrawalAmount, "50000000", "123456", true, ""},
		{"提现超过5000万一分钱", maxWithdrawalAmount, "50000000.01", "123456", false, "5000 万元"},
		{"提现低于最低金额", maxWithdrawalAmount, "99.99", "123456", false, "5000 万元"},
		{"提现金额超过两位小数", maxWithdrawalAmount, "100.001", "123456", false, "5000 万元"},
		{"提现交易密码无效", maxWithdrawalAmount, "50000000", "12345", false, "6 位数字"},
		{"充值仍允许500万", maxTransferAmount, "5000000", "123456", true, ""},
		{"充值仍拒绝超过500万", maxTransferAmount, "5000000.01", "123456", false, "500 万元"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := gin.New()
			router.POST("/transfer", func(c *gin.Context) {
				if _, ok := bindTransferInput(c, tc.maximum); ok {
					c.JSON(http.StatusOK, gin.H{"code": 200})
				}
			})
			request := httptest.NewRequest(http.MethodPost, "/transfer", strings.NewReader(`{"amount":`+tc.amount+`,"trade_pin":"`+tc.pin+`"}`))
			request.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, request)
			var result struct {
				Code int `json:"code"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if (result.Code == 200) != tc.allowed || (tc.hint != "" && !strings.Contains(recorder.Body.String(), tc.hint)) {
				t.Fatalf("金额校验结果错误：%s", recorder.Body.String())
			}
		})
	}
}

func TestWithdrawalTimeBeijingBoundaries(t *testing.T) {
	settings, err := parseMobileTradeSettings(`{"trade":{"allDay":true},"recharge":{"withdrawStart":"09:00:00","withdrawEnd":"16:00:00"}}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		at      string
		allowed bool
	}{
		{"2026-11-17T08:59:59+08:00", false},
		{"2026-11-17T09:00:00+08:00", true},
		{"2026-11-17T15:59:59.999+08:00", true},
		{"2026-11-17T16:00:00+08:00", false},
		{"2026-11-17T21:02:14+08:00", false},
		{"2026-11-17T01:00:00Z", true},
		{"2026-11-17T08:00:00Z", false},
		{"2026-11-17T01:00:00-05:00", true},
		{"2026-11-21T10:00:00+08:00", true},
	} {
		t.Run(tc.at, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339Nano, tc.at)
			if err != nil {
				t.Fatal(err)
			}
			err = validateWithdrawalTime(now, settings.Recharge.WithdrawStart, settings.Recharge.WithdrawEnd)
			if (err == nil) != tc.allowed {
				t.Fatalf("提现时段判断错误：allowed=%v，err=%v", tc.allowed, err)
			}
			if err != nil && !strings.Contains(err.Error(), "北京时间 09:00:00 至 16:00:00") {
				t.Fatalf("拒绝提示未说明有效时段：%v", err)
			}
		})
	}
}

func TestWithdrawalTimeInvalidConfigFailsClosed(t *testing.T) {
	now := time.Date(2026, 11, 17, 10, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	for _, config := range []string{
		`{}`,
		`{"recharge":{"withdrawStart":"","withdrawEnd":"16:00:00"}}`,
		`{"recharge":{"withdrawStart":"09:00","withdrawEnd":"16:00:00"}}`,
		`{"recharge":{"withdrawStart":"09:00:00","withdrawEnd":"24:00:00"}}`,
		`{"recharge":{"withdrawStart":"09:00:00","withdrawEnd":"09:00:00"}}`,
		`{"recharge":{"withdrawStart":"22:00:00","withdrawEnd":"06:00:00"}}`,
		`{"recharge":{"withdrawStart":"09:00:00.1","withdrawEnd":"16:00:00"}}`,
	} {
		settings, err := parseMobileTradeSettings(config)
		if err != nil {
			t.Fatal(err)
		}
		if err := validateWithdrawalTime(now, settings.Recharge.WithdrawStart, settings.Recharge.WithdrawEnd); err == nil || !strings.Contains(err.Error(), "配置异常") {
			t.Fatalf("无效配置不应放行：%s，%v", config, err)
		}
	}
}

func TestWithdrawalTimeReadsLatestSettingsIntegration(t *testing.T) {
	db := financingTestDB(t)
	setting := system.AppSystemSetting{Config: `{"recharge":{"withdrawStart":"09:00:00","withdrawEnd":"16:00:00"}}`}
	if err := db.Create(&setting).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 17, 17, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	if err := checkWithdrawalTime(db, now); err == nil {
		t.Fatal("17点不应允许提交提现")
	}
	if err := db.Model(&setting).Update("config", `{"recharge":{"withdrawStart":"09:00:00","withdrawEnd":"18:00:00"}}`).Error; err != nil {
		t.Fatal(err)
	}
	if err := checkWithdrawalTime(db, now); err != nil {
		t.Fatalf("应立即使用修改后的时段：%v", err)
	}
	if err := db.Model(&setting).Update("config", `{}`).Error; err != nil {
		t.Fatal(err)
	}
	if err := checkWithdrawalTime(db, now); err == nil {
		t.Fatal("配置缺失时不能放行")
	}
	if err := db.Delete(&setting).Error; err != nil {
		t.Fatal(err)
	}
	if err := checkWithdrawalTime(db, now); err == nil {
		t.Fatal("读取配置失败时不能放行")
	}
}
