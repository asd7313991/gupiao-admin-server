package customer

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"api-server/api/auth"
	"api-server/api/middleware"
	"api-server/api/response"
	"api-server/config"
	"api-server/db/pgdb"
	"api-server/db/pgdb/system"
)

func TestDeletedAccountActionsRequireAdministrator(t *testing.T) {
	for _, action := range []gin.HandlerFunc{Delete, Restore, Purge} {
		recorder := httptest.NewRecorder()
		context, _ := gin.CreateTestContext(recorder)
		context.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"id":123}`))
		context.Request.Header.Set("Content-Type", "application/json")
		action(context)
		var result struct {
			Code int `json:"code"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || result.Code != 401 {
			t.Fatal("未登录的账号操作必须在访问数据库前拒绝", result, err)
		}
	}
}

func TestDeletedAccountLifecycleIntegration(t *testing.T) {
	dsn := os.Getenv("DELETED_ACCOUNT_TEST_DSN")
	if dsn == "" {
		t.Skip("未配置独立账号删除测试数据库")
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
	schema := fmt.Sprintf("deleted_account_%d", time.Now().UnixNano())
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
		&system.Customer{}, &system.CustomerAccountAction{}, &system.CustomerFundRecord{},
		&system.TradeRecord{}, &system.TradePosition{}, &system.LimitOrder{},
		&system.FinanceRecharge{}, &system.FinanceWithdrawal{}, &system.CustomerBalanceCorrection{},
		&system.CustomerDevice{}, &system.CustomerWatchlist{},
	); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("user_id", uint(7))
		c.Set("account", "test-admin")
		c.Next()
	})
	router.DELETE("/customer", Delete)
	router.GET("/deleted", ListDeleted)
	router.POST("/restore", Restore)
	router.DELETE("/purge", Purge)
	router.GET("/active", List)
	router.GET("/protected", middleware.CustomerTokenVerify, func(c *gin.Context) { response.ReturnData(c, true) })
	type envelope struct {
		Code int             `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	call := func(method, path, body string) envelope {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(recorder, request)
		var result envelope
		if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
			return envelope{}
		}
		return result
	}
	payload := func(account system.Customer) string {
		return fmt.Sprintf(`{"id":%d,"confirm_phone":%q}`, account.ID, account.Phone)
	}
	mustCall := func(method, path string, account system.Customer) {
		t.Helper()
		if result := call(method, path, payload(account)); result.Code != 200 {
			t.Fatalf("操作失败：%s %s，%+v", method, path, result)
		}
	}
	newCustomer := func(phone string) system.Customer {
		t.Helper()
		account := system.Customer{Phone: phone, Name: "恢复测试", Password: "password-hash", TradePassword: "pin-hash",
			IDCard: "test-id", BankName: "测试银行", Verified: system.StatusEnabled, Status: system.StatusDisabled,
			FundStatus: system.StatusDisabled, Remark: "保留原状态"}
		if err := db.Create(&account).Error; err != nil {
			t.Fatal(err)
		}
		return account
	}

	t.Run("软删除列表及恢复保留资料并使旧登录失效", func(t *testing.T) {
		account := newCustomer("19900001101")
		active := newCustomer("19900001102")
		if err := db.Model(&account).Updates(map[string]any{"balance": 5000, "hkd_balance": 800, "frozen_balance": 100}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.First(&account, account.ID).Error; err != nil {
			t.Fatal(err)
		}
		oldKey, oldExpiry := config.JWTKey, config.JWTExpiration
		config.JWTKey, config.JWTExpiration = "test-deleted-account-key-not-for-production", time.Hour
		defer func() { config.JWTKey, config.JWTExpiration = oldKey, oldExpiry }()
		token, err := auth.CustomerJWTIssue(account.ID, account.Phone, account.SessionVersion)
		if err != nil {
			t.Fatal(err)
		}
		checkToken := func(token string) int {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "/protected", nil)
			request.Header.Set("Authorization", "Bearer "+token)
			router.ServeHTTP(recorder, request)
			var body envelope
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			return body.Code
		}
		if checkToken(token) != 200 {
			t.Fatal("测试登录凭证应有效")
		}
		mustCall(http.MethodDelete, "/customer", account)
		if checkToken(token) == 200 {
			t.Fatal("删除后旧登录不能访问")
		}
		secondDeleted := newCustomer("19900001103")
		mustCall(http.MethodDelete, "/customer", secondDeleted)
		result := call(http.MethodGet, "/deleted?phone=01101&name=恢复&page=1&pageSize=10", "")
		var deleted struct {
			Records []map[string]json.RawMessage `json:"records"`
			Total   int64                        `json:"total"`
		}
		if err := json.Unmarshal(result.Data, &deleted); err != nil || result.Code != 200 || deleted.Total != 1 || len(deleted.Records) != 1 {
			t.Fatal("已删除列表应支持组合模糊查询", result, err)
		}
		var deletedAt int64
		if err := json.Unmarshal(deleted.Records[0]["deleted_at"], &deletedAt); err != nil || deletedAt <= 0 {
			t.Fatal("必须返回有效删除时间", deletedAt, err)
		}
		for _, field := range []string{"password", "trade_password", "id_card_front", "verification_face", "id_card", "bank_card"} {
			if _, exists := deleted.Records[0][field]; exists {
				t.Fatal("已删除列表不应加载敏感认证及密码资料", field)
			}
		}
		for page, expectedID := range []uint{secondDeleted.ID, account.ID} {
			result := call(http.MethodGet, fmt.Sprintf("/deleted?phone=0110&page=%d&pageSize=1", page+1), "")
			var pageData struct {
				Records []struct {
					ID uint `json:"id"`
				} `json:"records"`
				Total int64 `json:"total"`
			}
			if err := json.Unmarshal(result.Data, &pageData); err != nil || result.Code != 200 || pageData.Total != 2 ||
				len(pageData.Records) != 1 || pageData.Records[0].ID != expectedID {
				t.Fatal("已删除列表须按删除时间倒序正确分页并保留筛选", page, result, err)
			}
		}
		activeResult := call(http.MethodGet, "/active?phone=0110", "")
		var activePage struct {
			Records []struct {
				ID uint `json:"id"`
			} `json:"records"`
			Total int64 `json:"total"`
		}
		if err := json.Unmarshal(activeResult.Data, &activePage); err != nil || activeResult.Code != 200 || activePage.Total != 1 ||
			len(activePage.Records) != 1 || activePage.Records[0].ID != active.ID {
			t.Fatal("正常列表不能显示已删除账号", activeResult, err)
		}
		for _, path := range []string{"/deleted?page=0", "/deleted?pageSize=0", "/deleted?pageSize=101"} {
			if result := call(http.MethodGet, path, ""); result.Code == 200 || result.Code == 0 {
				t.Fatal("无效分页应拒绝", path, result)
			}
		}
		mustCall(http.MethodPost, "/restore", account)
		var restored system.Customer
		if err := db.First(&restored, account.ID).Error; err != nil {
			t.Fatal(err)
		}
		if restored.SessionVersion <= account.SessionVersion || checkToken(token) == 200 {
			t.Fatal("恢复后旧登录不能重新生效")
		}
		freshToken, err := auth.CustomerJWTIssue(restored.ID, restored.Phone, restored.SessionVersion)
		if err != nil || checkToken(freshToken) != 200 {
			t.Fatal("重新签发的登录凭证应有效", err)
		}
		comparable := restored
		comparable.UpdatedAt, comparable.SessionVersion = account.UpdatedAt, account.SessionVersion
		if !reflect.DeepEqual(account, comparable) {
			t.Fatal("恢复不能改变原资金、身份、密码或启用状态")
		}
		if result := call(http.MethodPost, "/restore", payload(account)); result.Code == 200 || result.Code == 0 {
			t.Fatal("不能重复恢复正常账号")
		}
		if result := call(http.MethodDelete, "/purge", payload(account)); result.Code == 200 || result.Code == 0 {
			t.Fatal("不能彻底删除正常账号")
		}
		var actions []system.CustomerAccountAction
		if err := db.Where("customer_id = ?", account.ID).Order("id").Find(&actions).Error; err != nil ||
			len(actions) != 2 || actions[0].Action != "delete" || actions[1].Action != "restore" ||
			actions[0].OperatorID != 7 || actions[1].OperatorAccount != "test-admin" {
			t.Fatal("删除恢复应保存管理员审计", actions, err)
		}
	})

	t.Run("彻底删除拦截余额持仓及待处理业务并保留账务", func(t *testing.T) {
		account := newCustomer("19900001201")
		mustCall(http.MethodDelete, "/customer", account)
		for _, column := range []string{"balance", "hkd_balance", "frozen_balance", "hkd_frozen_balance", "strategy_balance"} {
			for _, value := range []float64{0.01, -0.01} {
				if err := db.Unscoped().Model(&account).Update(column, value).Error; err != nil {
					t.Fatal(err)
				}
				if result := call(http.MethodDelete, "/purge", payload(account)); result.Code == 200 || result.Code == 0 {
					t.Fatalf("存在资金或欠款不可删除：%s %v %+v", column, value, result)
				}
			}
			if err := db.Unscoped().Model(&account).Update(column, 0).Error; err != nil {
				t.Fatal(err)
			}
		}
		for _, model := range []any{
			&system.TradePosition{CustomerID: account.ID, Symbol: "000001.SZ", PositionQty: 100},
			&system.TradePosition{CustomerID: account.ID, Symbol: "000002.SZ", Margin: 200},
			&system.LimitOrder{CustomerID: account.ID, Symbol: "000001.SZ", Status: "pending"},
			&system.LimitOrder{CustomerID: account.ID, Symbol: "000002.SZ", Status: "cancelled", FrozenAmount: 20},
			&system.FinanceRecharge{CustomerID: account.ID, RequestID: "test-recharge-pending", Status: 2},
			&system.FinanceWithdrawal{CustomerID: account.ID, RequestID: "test-withdraw-pending", Status: 2},
		} {
			if err := db.Create(model).Error; err != nil {
				t.Fatal(err)
			}
			// 被误软删除的待处理记录也不能跳过核账。
			if err := db.Delete(model).Error; err != nil {
				t.Fatal(err)
			}
			if result := call(http.MethodDelete, "/purge", payload(account)); result.Code == 200 || result.Code == 0 {
				t.Fatalf("存在未结业务不可彻底删除：%T %+v", model, result)
			}
			if err := db.Unscoped().Delete(model).Error; err != nil {
				t.Fatal(err)
			}
		}
		wrongPhone := fmt.Sprintf(`{"id":%d,"confirm_phone":"wrong"}`, account.ID)
		if result := call(http.MethodDelete, "/purge", wrongPhone); result.Code == 200 || result.Code == 0 {
			t.Fatal("手机号未确认不能彻底删除")
		}
		history := []any{
			&system.TradeRecord{CustomerID: account.ID, Symbol: "000001.SZ", Direction: "买入", Amount: 1000},
			&system.CustomerFundRecord{CustomerID: account.ID, Amount: 100, Balance: 0},
			&system.CustomerBalanceCorrection{CustomerID: account.ID, OperatorID: 7, RequestID: "preserved-audit", Currency: "CNY", Reason: "历史核账"},
			&system.TradePosition{CustomerID: account.ID, Symbol: "000001.SZ", Status: 2},
			&system.LimitOrder{CustomerID: account.ID, Symbol: "000001.SZ", Status: "filled"},
			&system.FinanceRecharge{CustomerID: account.ID, RequestID: "settled-recharge", Status: 1},
			&system.FinanceWithdrawal{CustomerID: account.ID, RequestID: "settled-withdraw", Status: 3},
		}
		for _, record := range history {
			if err := db.Create(record).Error; err != nil {
				t.Fatal(err)
			}
		}
		material := filepath.Join(t.TempDir(), "verification-backup.jpg")
		if err := os.WriteFile(material, []byte("synthetic-material"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := db.Unscoped().Model(&account).Update("id_card_front", material).Error; err != nil {
			t.Fatal(err)
		}
		mustCall(http.MethodDelete, "/purge", account)
		var count int64
		if err := db.Unscoped().Model(&system.Customer{}).Where("id = ?", account.ID).Count(&count).Error; err != nil || count != 0 {
			t.Fatal("账号主资料应物理删除", count, err)
		}
		for _, record := range history {
			var count int64
			if err := db.Unscoped().Model(record).Where("customer_id = ?", account.ID).Count(&count).Error; err != nil || count != 1 {
				t.Fatalf("彻底删除不得级联移除历史账务和审计：%T %d %v", record, count, err)
			}
		}
		if _, err := os.Stat(material); err != nil {
			t.Fatal("账号主资料删除不应清理外部认证备份文件", err)
		}
		if result := call(http.MethodPost, "/restore", payload(account)); result.Code == 200 || result.Code == 0 {
			t.Fatal("彻底删除后不可恢复")
		}
		if result := call(http.MethodDelete, "/purge", payload(account)); result.Code == 200 || result.Code == 0 {
			t.Fatal("重复彻底删除应明确提示")
		}
		// 手机号仅在彻底删除后释放，新账号仍获得不同ID。
		replacement := newCustomer(account.Phone)
		if replacement.ID == account.ID {
			t.Fatal("不能将旧业务记录归入重注册账号")
		}
		var actions []system.CustomerAccountAction
		if err := db.Where("customer_id = ?", account.ID).Order("id").Find(&actions).Error; err != nil ||
			len(actions) != 2 || actions[1].Action != "purge" {
			t.Fatal("彻底删除审计应永久保留", actions, err)
		}
	})

	t.Run("审计写入失败操作全部回滚", func(t *testing.T) {
		account := newCustomer("19900001301")
		for _, action := range []string{"delete", "restore", "purge"} {
			if action == "restore" {
				mustCall(http.MethodDelete, "/customer", account)
			}
			var before system.Customer
			if err := db.Unscoped().First(&before, account.ID).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Exec(fmt.Sprintf("ALTER TABLE customer_account_actions ADD CONSTRAINT reject_account_audit CHECK (action <> '%s') NOT VALID", action)).Error; err != nil {
				t.Fatal(err)
			}
			method, path := http.MethodDelete, "/customer"
			if action == "restore" {
				method, path = http.MethodPost, "/restore"
			} else if action == "purge" {
				path = "/purge"
			}
			result := call(method, path, payload(account))
			if err := db.Exec("ALTER TABLE customer_account_actions DROP CONSTRAINT reject_account_audit").Error; err != nil {
				t.Fatal(err)
			}
			if result.Code == 200 || result.Code == 0 {
				t.Fatal("审计失败不能成功操作", action, result)
			}
			var after system.Customer
			if err := db.Unscoped().First(&after, account.ID).Error; err != nil || !reflect.DeepEqual(before, after) {
				t.Fatal("审计失败不能改变或删除原账号", action, err)
			}
		}
	})

	t.Run("恢复和彻底删除并发时只允许一种成功", func(t *testing.T) {
		account := newCustomer("19900001401")
		mustCall(http.MethodDelete, "/customer", account)
		results := make(chan envelope, 2)
		var wait sync.WaitGroup
		for _, action := range []struct{ method, path string }{{http.MethodPost, "/restore"}, {http.MethodDelete, "/purge"}} {
			wait.Add(1)
			go func(method, path string) {
				defer wait.Done()
				results <- call(method, path, payload(account))
			}(action.method, action.path)
		}
		wait.Wait()
		close(results)
		successes := 0
		for result := range results {
			if result.Code == 200 {
				successes++
			} else if result.Code == 0 {
				t.Fatal("操作响应解析失败")
			}
		}
		if successes != 1 {
			t.Fatal("并发操作只能成功一种", successes)
		}
	})
}
