package customer

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"

	"api-server/api/app/v1/private/admin/platform/finance"
	"api-server/config"
	"api-server/db/pgdb"
	"api-server/db/pgdb/system"
)

type frozenRepairResult struct {
	Code    int                                `json:"code"`
	Message string                             `json:"message"`
	Data    system.CustomerFrozenBalanceRepair `json:"data"`
}

func callFrozenRepair(body string, operatorID uint) frozenRepairResult {
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	context.Request.Header.Set("Content-Type", "application/json")
	if operatorID != 0 {
		context.Set("user_id", operatorID)
		context.Set("account", "test-admin")
	}
	RepairFrozenBalance(context)
	// 响应转换器将时间序列化为秒，此处只读取需要断言的审计字段。
	var result struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			ID              uint    `json:"id"`
			CustomerID      uint    `json:"customer_id"`
			OperatorID      uint    `json:"operator_id"`
			OperatorAccount string  `json:"operator_account"`
			Currency        string  `json:"currency"`
			Amount          float64 `json:"amount"`
			BalanceBefore   float64 `json:"balance_before"`
			BalanceAfter    float64 `json:"balance_after"`
			FrozenBefore    float64 `json:"frozen_before"`
			FrozenAfter     float64 `json:"frozen_after"`
			Reason          string  `json:"reason"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
		return frozenRepairResult{Message: fmt.Sprintf("响应无效：%v", err)}
	}
	return frozenRepairResult{Code: result.Code, Message: result.Message, Data: system.CustomerFrozenBalanceRepair{
		Model: gorm.Model{ID: result.Data.ID}, CustomerID: result.Data.CustomerID,
		OperatorID: result.Data.OperatorID, OperatorAccount: result.Data.OperatorAccount,
		Currency: result.Data.Currency, Amount: result.Data.Amount,
		BalanceBefore: result.Data.BalanceBefore, BalanceAfter: result.Data.BalanceAfter,
		FrozenBefore: result.Data.FrozenBefore, FrozenAfter: result.Data.FrozenAfter, Reason: result.Data.Reason,
	}}
}

func TestFrozenBalanceRepairRejectsInvalidInput(t *testing.T) {
	gin.SetMode(gin.TestMode)
	if result := callFrozenRepair(`{"id":1}`, 0); result.Code != 401 {
		t.Fatalf("未登录应在访问数据库前拒绝：%+v", result)
	}
	for _, body := range []string{
		`{"id":1,"request_id":"test","currency":"USD","reason":"核账"}`,
		`{"id":1,"request_id":" ","currency":"CNY","reason":"核账"}`,
		`{"id":1,"request_id":"test","currency":"HKD","reason":" "}`,
		`{"request_id":"test","currency":"CNY","reason":"核账"}`,
		fmt.Sprintf(`{"id":1,"request_id":"test","currency":"CNY","reason":%q}`, strings.Repeat("长", 501)),
		fmt.Sprintf(`{"id":1,"request_id":%q,"currency":"CNY","reason":"核账"}`, strings.Repeat("x", 65)),
	} {
		if result := callFrozenRepair(body, 7); result.Code != 400 {
			t.Fatalf("无效输入应在访问数据库前拒绝：%+v", result)
		}
	}
}

func TestFrozenBalanceRepairIntegration(t *testing.T) {
	dsn := os.Getenv("FROZEN_BALANCE_REPAIR_TEST_DSN")
	if dsn == "" {
		t.Skip("未配置独立冻结金额修复测试数据库")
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
	schema := fmt.Sprintf("frozen_balance_repair_%d", time.Now().UnixNano())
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
		&system.Customer{}, &system.CustomerFrozenBalanceRepair{}, &system.LimitOrder{},
		&system.FinanceWithdrawal{}, &system.TradePosition{}, &system.CustomerFundRecord{},
		&system.TradeRecord{}, &system.AppNotice{}, &system.AdminSound{}, &system.CustomerSaleFreeze{},
	); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	sequence := 0
	account := func() system.Customer {
		t.Helper()
		sequence++
		row := system.Customer{Phone: fmt.Sprintf("1998000%04d", sequence),
			Balance: 88348.26, FrozenBalance: 184151, HKDBalance: 800, HKDFrozenBalance: 60,
			StrategyBalance: 90, TotalProfit: 12, TotalLoss: 3}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.First(&row, row.ID).Error; err != nil {
			t.Fatal(err)
		}
		return row
	}
	read := func(id uint) system.Customer {
		t.Helper()
		var row system.Customer
		if err := db.First(&row, id).Error; err != nil {
			t.Fatal(err)
		}
		return row
	}
	payload := func(id uint, key, currency, reason string) string {
		return fmt.Sprintf(`{"id":%d,"request_id":%q,"currency":%q,"reason":%q}`, id, key, currency, reason)
	}
	unchanged := func(before system.Customer) {
		t.Helper()
		if after := read(before.ID); !reflect.DeepEqual(before, after) {
			t.Fatalf("拒绝或重试时账户不能改变：before=%+v after=%+v", before, after)
		}
	}
	released := func(before system.Customer, currency string, result frozenRepairResult) {
		t.Helper()
		if result.Code != 200 || result.Data.ID == 0 || result.Data.CustomerID != before.ID ||
			result.Data.OperatorID != 7 || result.Data.OperatorAccount != "test-admin" ||
			result.Data.Currency != currency || result.Data.Reason != "核账" || result.Data.FrozenAfter != 0 {
			t.Fatalf("修复结果或审计错误：%+v", result)
		}
		after := read(before.ID)
		expected := before
		amount, balance := before.FrozenBalance, before.Balance
		if currency == "CNY" {
			expected.Balance, expected.FrozenBalance = 272499.26, 0
		} else {
			amount, balance = before.HKDFrozenBalance, before.HKDBalance
			expected.HKDBalance, expected.HKDFrozenBalance = 860, 0
		}
		expected.UpdatedAt = after.UpdatedAt
		if !reflect.DeepEqual(expected, after) || result.Data.Amount != amount ||
			result.Data.FrozenBefore != amount || result.Data.BalanceBefore != balance ||
			result.Data.BalanceAfter != balance+amount {
			t.Fatalf("仅应在指定币种内转移冻结款，其他字段及总资金不变：before=%+v after=%+v audit=%+v", before, after, result.Data)
		}
	}
	createOrder := func(row *system.LimitOrder, deleted bool) {
		t.Helper()
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
		if deleted {
			if err := db.Delete(row).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	createWithdrawal := func(row *system.FinanceWithdrawal, deleted bool) {
		t.Helper()
		row.RequestID = fmt.Sprintf("W-test-%d-%s", row.CustomerID, row.Currency)
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
		if deleted {
			if err := db.Delete(row).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Run("人民币修复不处理持仓及已完成历史业务且重试不重复释放", func(t *testing.T) {
		before := account()
		position := system.TradePosition{CustomerID: before.ID, Symbol: "000158.SZ", Currency: "CNY",
			PositionQty: 15000, AvailableQty: 0, Margin: 74250, Status: 1}
		if err := db.Create(&position).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.First(&position, position.ID).Error; err != nil {
			t.Fatal(err)
		}
		order := system.LimitOrder{CustomerID: before.ID, Symbol: "000158.SZ", Status: "filled", FrozenAmount: 123}
		createOrder(&order, false)
		withdrawal := system.FinanceWithdrawal{CustomerID: before.ID, Currency: "CNY", Amount: 100, Status: 1}
		createWithdrawal(&withdrawal, false)
		body := payload(before.ID, "release-cny", "CNY", "核账")
		result := callFrozenRepair(body, 7)
		released(before, "CNY", result)
		after := read(before.ID)
		if retry := callFrozenRepair(body, 7); retry.Code != 200 || retry.Data.ID != result.Data.ID {
			t.Fatalf("重试须返回同一审计：%+v", retry)
		}
		unchanged(after)
		for _, change := range []struct {
			body  string
			admin uint
		}{
			{body, 8}, {payload(before.ID, "release-cny", "HKD", "核账"), 7},
			{payload(before.ID, "release-cny", "CNY", "不同原因"), 7},
			{payload(before.ID, "release-again", "CNY", "核账"), 7},
		} {
			if result := callFrozenRepair(change.body, change.admin); result.Code == 200 || result.Code == 0 {
				t.Fatalf("冲突请求或无冻结金额须明确拒绝：%+v", result)
			}
			unchanged(after)
		}
		var actual system.TradePosition
		if err := db.First(&actual, position.ID).Error; err != nil || !reflect.DeepEqual(position, actual) {
			t.Fatal("修复不能改动持仓或交收状态", err)
		}
		var actualOrder system.LimitOrder
		var actualWithdrawal system.FinanceWithdrawal
		if err := db.First(&actualOrder, order.ID).Error; err != nil || actualOrder.Status != order.Status || actualOrder.FrozenAmount != order.FrozenAmount {
			t.Fatal("修复不能改动历史挂单", err)
		}
		if err := db.First(&actualWithdrawal, withdrawal.ID).Error; err != nil || actualWithdrawal.Status != 1 {
			t.Fatal("修复不能改动历史提现", err)
		}
		var audit system.CustomerFrozenBalanceRepair
		if err := db.First(&audit, result.Data.ID).Error; err != nil || audit.Amount != 184151 ||
			audit.BalanceBefore != 88348.26 || audit.BalanceAfter != 272499.26 || audit.FrozenAfter != 0 {
			t.Fatal("后台审计必须持久化前后金额", err)
		}
	})
	t.Run("双币种业务隔离", func(t *testing.T) {
		for _, currency := range []string{"CNY", "HKD"} {
			before := account()
			other, symbol := "HKD", "02348.HK"
			if currency == "HKD" {
				other, symbol = "CNY", "000158.SZ"
			}
			order := system.LimitOrder{CustomerID: before.ID, Symbol: symbol, Status: "pending", Direction: "买入", FrozenAmount: 10}
			createOrder(&order, false)
			withdrawal := system.FinanceWithdrawal{CustomerID: before.ID, Currency: other, Status: 2, Amount: 10}
			createWithdrawal(&withdrawal, false)
			released(before, currency, callFrozenRepair(payload(before.ID, "isolate-"+currency, currency, "核账"), 7))
			after := read(before.ID)
			if result := callFrozenRepair(payload(before.ID, "block-other-"+currency, other, "核账"), 7); result.Code != 400 {
				t.Fatalf("另一币种有挂单仍应拒绝：%+v", result)
			}
			unchanged(after)
		}
	})
	t.Run("待成交挂单或待审核提现含软删除均阻止释放", func(t *testing.T) {
		for _, currency := range []string{"CNY", "HKD"} {
			for _, kind := range []string{"买入挂单", "卖出挂单", "软删除挂单", "提现", "软删除提现", "未知币种提现"} {
				before := account()
				symbol := "000158.SZ"
				if currency == "HKD" {
					symbol = "02348.HK"
				}
				if strings.Contains(kind, "挂单") {
					direction := "买入"
					if kind == "卖出挂单" {
						direction = "卖出"
					}
					order := system.LimitOrder{CustomerID: before.ID, Symbol: symbol, Status: "pending", Direction: direction}
					createOrder(&order, kind == "软删除挂单")
				} else {
					withdrawalCurrency := currency
					if kind == "未知币种提现" {
						withdrawalCurrency = ""
					}
					withdrawal := system.FinanceWithdrawal{CustomerID: before.ID, Currency: withdrawalCurrency, Status: 2, Amount: 10}
					createWithdrawal(&withdrawal, kind == "软删除提现")
				}
				result := callFrozenRepair(payload(before.ID, fmt.Sprintf("blocked-%d", before.ID), currency, "核账"), 7)
				if result.Code != 400 {
					t.Fatalf("%s %s未阻止释放：%+v", currency, kind, result)
				}
				unchanged(before)
			}
		}
	})
	t.Run("锁定零额负额及异常精度不能释放", func(t *testing.T) {
		for _, updates := range []map[string]interface{}{
			{"fund_status": 2}, {"frozen_balance": 0}, {"frozen_balance": -1},
			{"frozen_balance": 0.001}, {"balance": 0.001}, {"balance": 90071992547409.9},
		} {
			before := account()
			if err := db.Model(&before).Updates(updates).Error; err != nil {
				t.Fatal(err)
			}
			before = read(before.ID)
			result := callFrozenRepair(payload(before.ID, fmt.Sprintf("invalid-%d", before.ID), "CNY", "核账"), 7)
			if result.Code != 400 {
				t.Fatalf("异常账务须拒绝：%+v", result)
			}
			unchanged(before)
		}
		before := account()
		if err := db.Delete(&before).Error; err != nil {
			t.Fatal(err)
		}
		if result := callFrozenRepair(payload(before.ID, "deleted", "CNY", "核账"), 7); result.Code != 404 {
			t.Fatalf("已删除客户不能修复：%+v", result)
		}
	})
	t.Run("审计写入失败时两个余额字段一起回滚", func(t *testing.T) {
		before := account()
		if err := db.Exec("ALTER TABLE customer_frozen_balance_repairs ADD CONSTRAINT reject_repair CHECK (reason <> '拒绝写入') NOT VALID").Error; err != nil {
			t.Fatal(err)
		}
		result := callFrozenRepair(payload(before.ID, "rollback", "CNY", "拒绝写入"), 7)
		if err := db.Exec("ALTER TABLE customer_frozen_balance_repairs DROP CONSTRAINT reject_repair").Error; err != nil {
			t.Fatal(err)
		}
		if result.Code == 200 || result.Code == 0 {
			t.Fatalf("审计失败不能成功：%+v", result)
		}
		unchanged(before)
	})
	t.Run("相同或不同请求并发均不会重复释放", func(t *testing.T) {
		for _, sameKey := range []bool{false, true} {
			before := account()
			results := make(chan frozenRepairResult, 2)
			var wait sync.WaitGroup
			for index := 0; index < 2; index++ {
				key := fmt.Sprintf("concurrent-%d-%d", before.ID, index)
				if sameKey {
					key = fmt.Sprintf("same-%d", before.ID)
				}
				wait.Add(1)
				go func(key string) {
					defer wait.Done()
					results <- callFrozenRepair(payload(before.ID, key, "CNY", "核账"), 7)
				}(key)
			}
			wait.Wait()
			close(results)
			successes := 0
			for result := range results {
				if result.Code == 200 {
					successes++
				} else if result.Code != 400 {
					t.Fatalf("并发返回异常：%+v", result)
				}
			}
			expectedSuccesses := 1
			if sameKey {
				expectedSuccesses = 2
			}
			var audits int64
			if err := db.Model(&system.CustomerFrozenBalanceRepair{}).Where("customer_id = ?", before.ID).Count(&audits).Error; err != nil {
				t.Fatal(err)
			}
			after := read(before.ID)
			if successes != expectedSuccesses || audits != 1 || after.Balance != 272499.26 || after.FrozenBalance != 0 {
				t.Fatal("并发修复必须只转移一次资金", successes, audits, after)
			}
		}
	})
	t.Run("等待客户锁后重新检查并发提交的挂单及提现", func(t *testing.T) {
		for _, kind := range []string{"挂单", "提现"} {
			before := account()
			tx := db.Begin()
			if tx.Error != nil {
				t.Fatal(tx.Error)
			}
			var locked system.Customer
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, before.ID).Error; err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
			done := make(chan frozenRepairResult, 1)
			go func() {
				done <- callFrozenRepair(payload(before.ID, "race-"+kind, "CNY", "核账"), 7)
			}()
			select {
			case result := <-done:
				tx.Rollback()
				t.Fatalf("客户锁释放前不应完成修复：%+v", result)
			case <-time.After(100 * time.Millisecond):
			}
			var err error
			if kind == "挂单" {
				err = tx.Create(&system.LimitOrder{CustomerID: before.ID, Symbol: "000158.SZ", Status: "pending", Direction: "买入"}).Error
			} else {
				err = tx.Create(&system.FinanceWithdrawal{CustomerID: before.ID, RequestID: "race-withdrawal", Currency: "CNY", Status: 2, Amount: 10}).Error
			}
			if err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
			if err := tx.Commit().Error; err != nil {
				t.Fatal(err)
			}
			select {
			case result := <-done:
				if result.Code != 400 {
					t.Fatalf("并发提交的%s必须阻止修复：%+v", kind, result)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("修复未在客户锁释放后完成")
			}
			unchanged(before)
		}
	})
	t.Run("后台新建提现也必须等待同一客户锁", func(t *testing.T) {
		before := account()
		if err := db.Model(&before).Updates(map[string]interface{}{
			"bank_name": "测试银行", "bank_card": "6222000000000000",
		}).Error; err != nil {
			t.Fatal(err)
		}
		before = read(before.ID)
		tx := db.Begin()
		if tx.Error != nil {
			t.Fatal(tx.Error)
		}
		var locked system.Customer
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, before.ID).Error; err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		done := make(chan frozenRepairResult, 1)
		go func() {
			recorder := httptest.NewRecorder()
			context, _ := gin.CreateTestContext(recorder)
			body := fmt.Sprintf(`{"customer_phone":%q,"currency":"CNY","amount":10}`, before.Phone)
			context.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
			context.Request.Header.Set("Content-Type", "application/json")
			finance.SaveWithdrawal(context)
			var result struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
				result.Message = err.Error()
				result.Code = 0
			}
			done <- frozenRepairResult{Code: result.Code, Message: result.Message}
		}()
		select {
		case result := <-done:
			tx.Rollback()
			t.Fatalf("后台新提现不能绕过客户锁：%+v", result)
		case <-time.After(100 * time.Millisecond):
		}
		if err := tx.Commit().Error; err != nil {
			t.Fatal(err)
		}
		select {
		case result := <-done:
			if result.Code != 200 {
				t.Fatalf("释放客户锁后后台提现创建失败：%+v", result)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("后台提现未在客户锁释放后完成")
		}
		result := callFrozenRepair(payload(before.ID, "admin-withdrawal", "CNY", "核账"), 7)
		if result.Code != 400 || !strings.Contains(result.Message, "待审核提现") {
			t.Fatalf("后台创建的待审核提现必须阻止修复：%+v", result)
		}
		after := read(before.ID)
		if after.Balance != before.Balance-10 || after.FrozenBalance != before.FrozenBalance+10 {
			t.Fatalf("后台提现创建应立即冻结10元：%+v", after)
		}
	})
	t.Run("卖出待交收即使到期或软删除也不能被修复提前释放", func(t *testing.T) {
		for _, currency := range []string{"CNY", "HKD"} {
			before := account()
			freeze := system.CustomerSaleFreeze{CustomerID: before.ID, Currency: currency, Symbol: "sale", Amount: 10, ReleaseAt: time.Now().Add(-time.Hour).Unix()}
			if err := db.Create(&freeze).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Delete(&freeze).Error; err != nil {
				t.Fatal(err)
			}
			result := callFrozenRepair(payload(before.ID, "sale-"+currency, currency, "核账"), 7)
			if result.Code != 400 || !strings.Contains(result.Message, "卖出待交收") {
				t.Fatalf("正常卖出冻结必须受保护：%+v", result)
			}
			unchanged(before)
		}
	})
	for _, model := range []interface{}{&system.CustomerFundRecord{}, &system.TradeRecord{}, &system.AppNotice{}} {
		var count int64
		if err := db.Unscoped().Model(model).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("修复不能产生客户流水、成交或通知：%T count=%d err=%v", model, count, err)
		}
	}
}
