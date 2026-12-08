package customer

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"api-server/config"
	"api-server/db/pgdb"
	"api-server/db/pgdb/system"
)

func TestCorrectionCents(t *testing.T) {
	for _, amount := range []float64{0.01, 0.29, -2052, 12.34} {
		cents, valid := correctionCents(amount)
		if !valid || cents != int64(math.Round(amount*100)) {
			t.Fatalf("有效金额被拒绝：%v", amount)
		}
	}
	for _, amount := range []float64{0.001, -1.234, math.NaN(), math.Inf(1), 1e20} {
		if _, valid := correctionCents(amount); valid {
			t.Fatalf("无效金额被接受：%v", amount)
		}
	}
}

func TestBalanceCorrectionIntegration(t *testing.T) {
	dsn := os.Getenv("BALANCE_CORRECTION_TEST_DSN")
	if dsn == "" {
		t.Skip("未配置独立余额修正测试数据库")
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
	schema := fmt.Sprintf("balance_correction_%d", time.Now().UnixNano())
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
	if err := db.AutoMigrate(
		&system.Customer{}, &system.CustomerBalanceCorrection{}, &system.CustomerFundRecord{},
		&system.TradeRecord{}, &system.AppNotice{},
	); err != nil {
		t.Fatal(err)
	}
	account := system.Customer{
		Phone: "19900000011", Balance: 5000, HKDBalance: 800, FrozenBalance: 100,
		HKDFrozenBalance: 60, StrategyBalance: 90, TotalProfit: 12, TotalLoss: 3,
	}
	if err := db.Create(&account).Error; err != nil {
		t.Fatal(err)
	}
	type result struct {
		Code int `json:"code"`
		Data struct {
			ID              uint    `json:"id"`
			CustomerID      uint    `json:"customer_id"`
			OperatorID      uint    `json:"operator_id"`
			OperatorAccount string  `json:"operator_account"`
			Currency        string  `json:"currency"`
			Amount          float64 `json:"amount"`
			BalanceBefore   float64 `json:"balance_before"`
			BalanceAfter    float64 `json:"balance_after"`
			Reason          string  `json:"reason"`
		} `json:"data"`
	}
	gin.SetMode(gin.TestMode)
	call := func(body string, operatorID uint) result {
		recorder := httptest.NewRecorder()
		context, _ := gin.CreateTestContext(recorder)
		context.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		context.Request.Header.Set("Content-Type", "application/json")
		if operatorID != 0 {
			context.Set("user_id", operatorID)
			context.Set("account", "test-admin")
		}
		CorrectBalance(context)
		var response result
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			return result{}
		}
		return response
	}
	payload := func(requestID, currency string, amount float64, reason string) string {
		return fmt.Sprintf(`{"id":%d,"request_id":%q,"currency":%q,"amount":%g,"reason":%q}`, account.ID, requestID, currency, amount, reason)
	}
	assertBalances := func(cny, hkd float64) {
		t.Helper()
		var actual system.Customer
		if err := db.First(&actual, account.ID).Error; err != nil {
			t.Fatal(err)
		}
		if actual.Balance != cny || actual.HKDBalance != hkd ||
			actual.FrozenBalance != account.FrozenBalance || actual.HKDFrozenBalance != account.HKDFrozenBalance ||
			actual.StrategyBalance != account.StrategyBalance || actual.TotalProfit != account.TotalProfit || actual.TotalLoss != account.TotalLoss {
			t.Fatalf("仅应修改指定币种可用余额：CNY=%v HKD=%v", actual.Balance, actual.HKDBalance)
		}
	}
	response := call(payload("correct-cny", "CNY", -2052, "核账修正本金"), 7)
	if response.Code != 200 || response.Data.ID == 0 || response.Data.CustomerID != account.ID ||
		response.Data.OperatorID != 7 || response.Data.OperatorAccount != "test-admin" ||
		response.Data.BalanceBefore != 5000 || response.Data.BalanceAfter != 2948 ||
		response.Data.Amount != -2052 || response.Data.Reason != "核账修正本金" {
		t.Fatalf("扣款与后台审计错误：%+v", response)
	}
	assertBalances(2948, 800)
	if response := call(payload("correct-hkd", "HKD", 12.34, "港币核账"), 7); response.Code != 200 {
		t.Fatalf("港币修正失败：%+v", response)
	}
	assertBalances(2948, 812.34)
	if retry := call(payload("correct-cny", "CNY", -2052, "核账修正本金"), 7); retry.Code != 200 || retry.Data.ID != response.Data.ID {
		t.Fatal("相同请求重试必须返回同一审计，不得再次扣款")
	}
	for _, tc := range []struct {
		name, body string
		operatorID uint
	}{
		{"未登录", payload("unauthorized", "CNY", 1, "核账"), 0},
		{"相同编号不同金额", payload("correct-cny", "CNY", -100, "核账修正本金"), 7},
		{"相同编号不同管理员", payload("correct-cny", "CNY", -2052, "核账修正本金"), 8},
		{"余额不足", payload("insufficient", "CNY", -3000, "核账"), 7},
		{"零金额", payload("zero", "CNY", 0, "核账"), 7},
		{"分以下金额", payload("precision", "CNY", 0.001, "核账"), 7},
		{"金额超出范围", payload("overflow", "CNY", 1e20, "核账"), 7},
		{"币种无效", payload("currency", "USD", 1, "核账"), 7},
		{"无原因", payload("reason", "CNY", 1, "  "), 7},
		{"原因过长", payload("long-reason", "CNY", 1, strings.Repeat("长", 501)), 7},
		{"无请求编号", payload("", "CNY", 1, "核账"), 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if response := call(tc.body, tc.operatorID); response.Code == 200 || response.Code == 0 {
				t.Fatalf("无效请求应明确报错：%+v", response)
			}
			assertBalances(2948, 812.34)
		})
	}
	t.Run("资金锁定时拒绝新修正", func(t *testing.T) {
		if err := db.Model(&account).Update("fund_status", system.StatusDisabled).Error; err != nil {
			t.Fatal(err)
		}
		response := call(payload("locked", "CNY", 1, "核账"), 7)
		if err := db.Model(&account).Update("fund_status", system.StatusEnabled).Error; err != nil {
			t.Fatal(err)
		}
		if response.Code == 200 || response.Code == 0 {
			t.Fatal("锁定账户不能直接修正余额")
		}
		assertBalances(2948, 812.34)
	})
	t.Run("审计失败余额回滚", func(t *testing.T) {
		if err := db.Exec("ALTER TABLE customer_balance_corrections ADD CONSTRAINT reject_audit CHECK (reason <> '拒绝写入') NOT VALID").Error; err != nil {
			t.Fatal(err)
		}
		response := call(payload("rollback", "CNY", -10, "拒绝写入"), 7)
		if err := db.Exec("ALTER TABLE customer_balance_corrections DROP CONSTRAINT reject_audit").Error; err != nil {
			t.Fatal(err)
		}
		if response.Code == 200 || response.Code == 0 {
			t.Fatal("审计失败不能返回成功")
		}
		assertBalances(2948, 812.34)
	})
	t.Run("并发扣款不能扣成负数", func(t *testing.T) {
		var wait sync.WaitGroup
		results := make(chan result, 2)
		for i := 0; i < 2; i++ {
			wait.Add(1)
			go func(index int) {
				defer wait.Done()
				results <- call(payload(fmt.Sprintf("concurrent-%d", index), "CNY", -2000, "并发核账"), 7)
			}(i)
		}
		wait.Wait()
		close(results)
		successes := 0
		for response := range results {
			if response.Code == 200 {
				successes++
			} else if response.Code == 0 {
				t.Fatal("响应解析失败")
			}
		}
		if successes != 1 {
			t.Fatalf("并发扣款仅应成功一次：%d", successes)
		}
		assertBalances(948, 812.34)
	})
	t.Run("并发重试相同请求只入账一次", func(t *testing.T) {
		var wait sync.WaitGroup
		results := make(chan result, 2)
		for i := 0; i < 2; i++ {
			wait.Add(1)
			go func() {
				defer wait.Done()
				results <- call(payload("concurrent-replay", "HKD", -0.29, "重复请求核账"), 7)
			}()
		}
		wait.Wait()
		close(results)
		var auditID uint
		for response := range results {
			if response.Code != 200 || response.Data.ID == 0 || (auditID != 0 && response.Data.ID != auditID) {
				t.Fatal("并发相同请求必须返回同一成功审计", response)
			}
			auditID = response.Data.ID
		}
		assertBalances(948, 812.05)
	})
	var auditCount int64
	if err := db.Model(&system.CustomerBalanceCorrection{}).Count(&auditCount).Error; err != nil || auditCount != 4 {
		t.Fatalf("仅成功的四次修正保留后台审计：%d %v", auditCount, err)
	}
	for _, model := range []any{&system.CustomerFundRecord{}, &system.TradeRecord{}, &system.AppNotice{}} {
		var count int64
		if err := db.Model(model).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("余额修正不得产生客户资金流水、成交或通知：%T %d %v", model, count, err)
		}
	}
}
