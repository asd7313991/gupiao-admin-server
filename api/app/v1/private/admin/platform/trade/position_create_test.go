package trade

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"api-server/config"
	"api-server/db/pgdb"
	"api-server/db/pgdb/system"
	"api-server/util/positionbasis"
	"api-server/util/positionsettlement"
)

func TestSaveManualPositionFiveTimesIntegration(t *testing.T) {
	dsn := os.Getenv("POSITION_BASIS_TEST_DSN")
	if dsn == "" {
		t.Skip("未配置独立持仓测试数据库")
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
	schema := fmt.Sprintf("manual_position_%d", time.Now().UnixNano())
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
	if err := db.AutoMigrate(&system.Customer{}, &system.CustomerSaleFreeze{}, &system.StockSecurity{}, &system.TradePosition{}, &system.TradeRecord{}, &system.CustomerFundRecord{}, &system.LimitOrder{}, &system.PositionSettlementReview{}, &system.AppSystemSetting{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&system.AppSystemSetting{Config: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	customer := system.Customer{Phone: "19900000001", Balance: 100000, FrozenBalance: 100, HKDBalance: 20000}
	if err := db.Create(&customer).Error; err != nil {
		t.Fatal(err)
	}
	securities := []system.StockSecurity{
		{Code: "001317", Symbol: "001317.SZ", Name: "测试A股", LastPrice: 52.45},
		{Code: "09889", Symbol: "09889.HK", Name: "测试港股", LastPrice: 3},
	}
	if err := db.Create(&securities).Error; err != nil {
		t.Fatal(err)
	}
	existing := system.TradePosition{
		CustomerID: customer.ID, Symbol: "000002.SZ", Currency: "CNY",
		QuantityBasis: positionbasis.Actual, PositionQty: 301, AvailableQty: 301,
		CostPrice: 52.45, CurrentPrice: 52.45, MarketValue: 15787.45,
		TotalCost: 15787.45, Margin: 15787.45, Leverage: 1, Status: 1,
	}
	if err := db.Create(&existing).Error; err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/positions", SavePosition)
	router.PUT("/positions", SavePosition)
	save := func(method string, input any) (int, system.TradePosition) {
		t.Helper()
		body, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(method, "/positions", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		var result struct {
			Code int                        `json:"code"`
			Data map[string]json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		// 通用响应的时间是数字时间戳，此处只回读持仓数值字段。
		delete(result.Data, "created_at")
		delete(result.Data, "updated_at")
		delete(result.Data, "deleted_at")
		values, err := json.Marshal(result.Data)
		if err != nil {
			t.Fatal(err)
		}
		var position system.TradePosition
		if err := json.Unmarshal(values, &position); err != nil {
			t.Fatal(err)
		}
		return result.Code, position
	}
	near := func(actual, expected float64) {
		t.Helper()
		if math.Abs(actual-expected) > 0.000001 {
			t.Fatalf("实际=%v，预期=%v", actual, expected)
		}
	}
	for index, submittedLeverage := range []float64{0, 1, 5, 20} {
		code, saved := save(http.MethodPost, map[string]any{
			"phone": customer.Phone, "symbol": "001317.SZ", "cost_price": 52.45,
			"position_qty": 301, "leverage": submittedLeverage, "quantity_basis": 0,
		})
		if code != 200 || saved.ID == 0 {
			t.Fatalf("新增持仓失败：%d", code)
		}
		var stored system.TradePosition
		if err := db.First(&stored, saved.ID).Error; err != nil {
			t.Fatal(err)
		}
		expectedQuantity := 301 * float64(index+1)
		expectedCost := expectedQuantity * 52.45
		for _, record := range []system.TradePosition{saved, stored} {
			if record.QuantityBasis != positionbasis.Actual || record.Leverage != 5 || record.Currency != "CNY" ||
				record.PositionQty != expectedQuantity || record.AvailableQty != 0 || record.UnsettledQty != expectedQuantity ||
				!record.SettlementVerified {
				t.Fatalf("实际股数、成本或5倍孖展错误：%+v", record)
			}
			near(record.TotalCost, expectedCost)
			near(record.CostPrice, 52.45)
			near(record.Margin, expectedCost/5)
			near(record.MarketValue, expectedCost)
			near(record.ProfitLoss, 0)
		}
		refreshPositionMarketValues(&stored, 53.45)
		near(stored.MarketValue, expectedQuantity*53.45)
		near(stored.ProfitLoss, expectedQuantity)
		near(stored.Margin, expectedCost/5)
		near(stored.ProfitRate, positionbasis.Money(expectedQuantity/expectedCost*100))
	}

	var target system.TradePosition
	if err := db.Where("customer_id = ? AND symbol = ? AND leverage = ?", customer.ID, "001317.SZ", 5).
		First(&target).Error; err != nil {
		t.Fatal(err)
	}
	nextTradingDay, err := positionsettlement.NextTradingDay(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	laterTradingDay, err := positionsettlement.NextTradingDay(nextTradingDay.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	duplicates := []system.TradePosition{
		{
			CustomerID: customer.ID, Symbol: target.Symbol, StockName: target.StockName, Currency: "CNY",
			QuantityBasis: positionbasis.Actual, PositionQty: 100, AvailableQty: 100, SettlementVerified: true,
			CostPrice: 10, TotalCost: 1000, Margin: 200, Leverage: 5, CurrentPrice: 52.45,
			Status: system.StatusEnabled, BuyAt: time.Now().AddDate(0, 0, -10).Unix(),
		},
		{
			CustomerID: customer.ID, Symbol: target.Symbol, StockName: target.StockName, Currency: "CNY",
			QuantityBasis: positionbasis.Actual, PositionQty: 50, AvailableQty: 30, UnsettledQty: 20,
			SellableAt: laterTradingDay.Unix(), SettlementVerified: true,
			CostPrice: 20, TotalCost: 1000, Margin: 200, Leverage: 5, CurrentPrice: 52.45,
			Status: system.StatusEnabled, BuyAt: time.Now().AddDate(0, 0, -5).Unix(),
		},
	}
	if err := db.Create(&duplicates).Error; err != nil {
		t.Fatal(err)
	}
	mergeCode, merged := save(http.MethodPost, map[string]any{
		"phone": customer.Phone, "symbol": "001317.SZ", "cost_price": 52.45,
		"position_qty": 301, "buy_at": time.Now().Unix(),
	})
	if mergeCode != 200 || merged.ID != target.ID {
		t.Fatalf("新持仓应合并到现有持仓：%d，%+v", mergeCode, merged)
	}
	if merged.PositionQty != 1655 || merged.AvailableQty != 130 || merged.UnsettledQty != 1525 ||
		merged.SellableAt != laterTradingDay.Unix() || !merged.SettlementVerified {
		t.Fatalf("合并后数量或T+1交收状态错误：%+v", merged)
	}
	near(merged.TotalCost, 80937.25)
	near(merged.CostPrice, 80937.25/1655)
	near(merged.Margin, 16187.45)
	for _, duplicate := range duplicates {
		var removed system.TradePosition
		if err := db.Unscoped().First(&removed, duplicate.ID).Error; err != nil || !removed.DeletedAt.Valid {
			t.Fatalf("已有重复持仓应保留记录并软删除：%+v，%v", removed, err)
		}
	}
	var activeRows int64
	if err := db.Model(&system.TradePosition{}).
		Where("customer_id = ? AND symbol = ? AND status = ? AND position_qty > 0", customer.ID, target.Symbol, system.StatusEnabled).
		Count(&activeRows).Error; err != nil || activeRows != 1 {
		t.Fatalf("合并后同一股票应只保留一条活跃持仓：%d，%v", activeRows, err)
	}
	var untouched system.TradePosition
	if err := db.First(&untouched, existing.ID).Error; err != nil {
		t.Fatal(err)
	}
	if untouched.Leverage != 1 || untouched.Margin != 15787.45 {
		t.Fatal("新增规则不能自动修改已有1倍持仓")
	}
	var tradesBeforeEdit []system.TradeRecord
	var fundsBeforeEdit []system.CustomerFundRecord
	if err := db.Order("id").Find(&tradesBeforeEdit).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Order("id").Find(&fundsBeforeEdit).Error; err != nil {
		t.Fatal(err)
	}
	code, saved := save(http.MethodPut, untouched)
	if code != 200 || saved.Leverage != 1 || saved.Margin != 15787.45 {
		t.Fatal("仅编辑已有持仓不能自动改成5倍")
	}
	if err := db.Model(&untouched).Updates(map[string]any{"margin": 16564.45, "margin_call_level": 18, "supplemental_margin": nil}).Error; err != nil {
		t.Fatal(err)
	}
	untouched.Margin = 0
	forged := 999999.0
	untouched.SupplementalMargin = &forged
	code, saved = save(http.MethodPut, untouched)
	if code != 200 || saved.SupplementalMargin == nil || *saved.SupplementalMargin != 777 || saved.MarginCallLevel != 18 {
		t.Fatal("普通编辑不能抹掉真实追加担保金、伪造追加额或重置已补仓档位", code, saved)
	}
	near(saved.Margin, 16564.45)
	near(saved.BaseMargin, 15787.45)
	untouched.CostPrice = 52.46
	code, saved = save(http.MethodPut, untouched)
	if code != 200 || saved.SupplementalMargin == nil || *saved.SupplementalMargin != 777 {
		t.Fatal("人工调整成本仍须原额保留已经扣入的追加担保金")
	}
	near(saved.Margin, 16567.46)
	review := struct {
		system.TradePosition
		ConfirmSettlement bool    `json:"confirm_settlement"`
		PendingQuantity   float64 `json:"pending_quantity"`
		PendingBuyAt      int64   `json:"pending_buy_at"`
	}{saved, true, 100, time.Now().Unix()}
	code, saved = save(http.MethodPut, review)
	if code != 200 || !saved.SettlementVerified || saved.AvailableQty != saved.PositionQty-100 || saved.UnsettledQty != 100 {
		t.Fatal("旧持仓审核后应拆分为可卖股数和100待交收", code, saved)
	}
	var reviews int64
	if err := db.Model(&system.PositionSettlementReview{}).Where("position_id = ?", saved.ID).Count(&reviews).Error; err != nil || reviews != 1 {
		t.Fatal("交收核对应保存审计快照", reviews, err)
	}
	saved.AvailableQty, saved.UnsettledQty = 301, 0
	code, saved = save(http.MethodPut, saved)
	if code != 200 || saved.AvailableQty != 201 || saved.UnsettledQty != 100 {
		t.Fatal("未勾选核对不能直接伪造可卖股数", code, saved)
	}
	pending := system.LimitOrder{CustomerID: customer.ID, Symbol: saved.Symbol, Direction: "卖出", Status: "pending", Quantity: 100}
	if err := db.Create(&pending).Error; err != nil {
		t.Fatal(err)
	}
	if code, _ := save(http.MethodPut, review); code != 400 {
		t.Fatal("待成交卖单未撤销前不得覆盖交收股数")
	}
	untouched.Leverage = 5
	if code, _ := save(http.MethodPut, untouched); code != 400 {
		t.Fatal("不能借普通编辑跳过旧持仓孖展资金转换")
	}
	if code, _ := save(http.MethodPost, map[string]any{
		"phone": customer.Phone, "symbol": "09889.HK", "cost_price": 3, "position_qty": 100,
	}); code != 400 {
		t.Fatal("港股仍应禁止手工新增")
	}
	var after system.Customer
	if err := db.First(&after, customer.ID).Error; err != nil {
		t.Fatal(err)
	}
	near(after.Balance, customer.Balance-5*(3157.49+5))
	if after.FrozenBalance != customer.FrozenBalance || after.HKDBalance != customer.HKDBalance {
		t.Fatal("A股新增不能改变冻结资金或港币余额")
	}
	for _, model := range []any{&system.TradeRecord{}, &system.CustomerFundRecord{}} {
		var count int64
		if err := db.Model(model).Count(&count).Error; err != nil || count != 5 {
			t.Fatal("每次新增或合并生成一笔成交和资金流水，编辑不新增流水", count, err)
		}
	}
	var tradesAfterEdit []system.TradeRecord
	var fundsAfterEdit []system.CustomerFundRecord
	if err := db.Order("id").Find(&tradesAfterEdit).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Order("id").Find(&fundsAfterEdit).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(tradesBeforeEdit, tradesAfterEdit) || !reflect.DeepEqual(fundsBeforeEdit, fundsAfterEdit) {
		t.Fatal("普通编辑不应添加来源备注、改写成交或生成客户资金流水")
	}

	t.Run("余额不足及流水失败全部回滚", func(t *testing.T) {
		var before system.Customer
		if err := db.First(&before, customer.ID).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&customer).Update("balance", 3157.49).Error; err != nil {
			t.Fatal(err)
		}
		input := map[string]any{"phone": customer.Phone, "symbol": "001317.SZ", "cost_price": 52.45, "position_qty": 301}
		if code, _ := save(http.MethodPost, input); code != 400 {
			t.Fatal("余额只够本金但不足手续费时必须拒绝", code)
		}
		if err := db.Model(&customer).Update("balance", before.Balance).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Exec("ALTER TABLE trade_records ADD CONSTRAINT reject_manual_buy CHECK (direction <> '买入') NOT VALID").Error; err != nil {
			t.Fatal(err)
		}
		code, _ := save(http.MethodPost, input)
		if err := db.Exec("ALTER TABLE trade_records DROP CONSTRAINT reject_manual_buy").Error; err != nil {
			t.Fatal(err)
		}
		if code == 200 {
			t.Fatal("成交记录失败不能扣款或新增持仓")
		}
		var actual system.Customer
		if err := db.First(&actual, customer.ID).Error; err != nil {
			t.Fatal(err)
		}
		near(actual.Balance, before.Balance)
		var position system.TradePosition
		if err := db.First(&position, merged.ID).Error; err != nil {
			t.Fatal(err)
		}
		near(position.PositionQty, merged.PositionQty)
		for _, model := range []any{&system.TradeRecord{}, &system.CustomerFundRecord{}} {
			var count int64
			if err := db.Model(model).Count(&count).Error; err != nil || count != 5 {
				t.Fatal("失败请求不得遗留成交或资金流水", count, err)
			}
		}
	})

	t.Run("新增和平仓按正常费用守恒且不可重复结算", func(t *testing.T) {
		account := system.Customer{Phone: "19900000002", Balance: 5000, HKDBalance: 20000}
		security := system.StockSecurity{Code: "000890", Symbol: "000890.SZ", Name: "账务测试", LastPrice: 5.74}
		if err := db.Create(&account).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&security).Error; err != nil {
			t.Fatal(err)
		}
		buyAt := time.Now().AddDate(0, 0, -10).Unix()
		code, position := save(http.MethodPost, map[string]any{
			"phone": account.Phone, "symbol": security.Symbol, "cost_price": 5.4, "position_qty": 1900, "buy_at": buyAt,
		})
		if code != 200 {
			t.Fatal("新增失败", code)
		}
		var actual system.Customer
		if err := db.First(&actual, account.ID).Error; err != nil {
			t.Fatal(err)
		}
		near(actual.Balance, 2943)
		near(position.Margin, 2052)
		near(position.ProfitLoss, 646)
		near(actual.Balance+position.Margin+position.ProfitLoss, 5641)
		var buy system.TradeRecord
		if err := db.Where("customer_id = ? AND direction = ?", account.ID, "买入").First(&buy).Error; err != nil {
			t.Fatal(err)
		}
		near(buy.Amount, 10260)
		near(buy.Commission, 5)
		if buy.TradeAt != buyAt || buy.QuantityBasis != positionbasis.Actual || buy.Leverage != 5 {
			t.Fatal("买入记录应保留实际股数、孖展及填写的买入时间", buy)
		}
		var flow system.CustomerFundRecord
		if err := db.Where("customer_id = ?", account.ID).First(&flow).Error; err != nil {
			t.Fatal(err)
		}
		if buy.Remark != "买入成交" || flow.Type != "买入成交" || strings.Contains(flow.Remark, "后台") ||
			strings.Contains(flow.Remark, "移动端") || flow.Direction != "扣款" || flow.Currency != "CNY" {
			t.Fatal("客户成交和资金记录应使用正常买入表述，不标记操作端来源", buy.Remark, flow.Type, flow.Remark)
		}
		near(flow.Amount, 2057)
		near(flow.Balance, 2943)
		router.POST("/close", ForceClosePosition)
		closePosition := func() int {
			body := fmt.Sprintf(`{"id":%d}`, position.ID)
			request := httptest.NewRequest(http.MethodPost, "/close", bytes.NewBufferString(body))
			request.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, request)
			var envelope struct {
				Code int `json:"code"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			return envelope.Code
		}
		// 先制造资金流水写入失败，验证此前保存的成交和撤单也会回滚。
		order := system.LimitOrder{CustomerID: account.ID, Symbol: position.Symbol, Direction: "卖出", Status: "pending", Quantity: 100, FrozenQuantity: 100}
		if err := db.Create(&order).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Exec("ALTER TABLE customer_fund_records ADD CONSTRAINT reject_manual_close CHECK (type <> '卖出成交')").Error; err != nil {
			t.Fatal(err)
		}
		code = closePosition()
		if err := db.Exec("ALTER TABLE customer_fund_records DROP CONSTRAINT reject_manual_close").Error; err != nil {
			t.Fatal(err)
		}
		if code == 200 {
			t.Fatal("流水失败不能返回平仓成功")
		}
		if err := db.First(&actual, account.ID).Error; err != nil {
			t.Fatal(err)
		}
		near(actual.Balance, 2943)
		if err := db.First(&order, order.ID).Error; err != nil || order.Status != "pending" {
			t.Fatal("平仓失败应回滚撤单", order, err)
		}
		if code := closePosition(); code != 200 {
			t.Fatal("平仓失败", code)
		}
		if code := closePosition(); code != 400 {
			t.Fatal("重复平仓必须拒绝", code)
		}
		if err := db.First(&actual, account.ID).Error; err != nil {
			t.Fatal(err)
		}
		near(actual.Balance, 5629.46)
		near(actual.HKDBalance, 20000)
		near(actual.TotalProfit, 634.46)
		var sell system.TradeRecord
		if err := db.Where("customer_id = ? AND direction = ?", account.ID, "卖出").First(&sell).Error; err != nil {
			t.Fatal(err)
		}
		near(sell.Amount, 10906)
		near(sell.Commission, 5)
		near(sell.StampDuty, 5.45)
		near(sell.TransferFee, 1.09)
		if sell.RealizedProfit == nil || sell.RealizedCost == nil {
			t.Fatal("卖出必须保存已实现盈亏及成本")
		}
		near(*sell.RealizedProfit, 634.46)
		near(*sell.RealizedCost, 10260)
		var closeFlow system.CustomerFundRecord
		if err := db.Where("customer_id = ? AND id > ?", account.ID, flow.ID).First(&closeFlow).Error; err != nil {
			t.Fatal(err)
		}
		if sell.Remark != "卖出成交" || closeFlow.Type != "卖出成交" ||
			strings.Contains(closeFlow.Remark, "后台") || strings.Contains(closeFlow.Remark, "强平") ||
			strings.Contains(closeFlow.Remark, "移动端") {
			t.Fatal("客户可见平仓记录应使用正常卖出表述", sell.Remark, closeFlow.Type, closeFlow.Remark)
		}
		near(closeFlow.Amount, 2686.46)
		near(closeFlow.Balance, 5629.46)
		for _, model := range []any{&system.TradeRecord{}, &system.CustomerFundRecord{}} {
			var count int64
			if err := db.Model(model).Where("customer_id = ?", account.ID).Count(&count).Error; err != nil || count != 2 {
				t.Fatal("买入、平仓各一笔流水，失败及重复请求不得留额外流水", count, err)
			}
		}
		if err := db.First(&position, position.ID).Error; err != nil {
			t.Fatal(err)
		}
		if position.PositionQty != 0 || position.Margin != 0 || position.Status != system.StatusDisabled {
			t.Fatal("平仓后不能遗留持仓本金", position)
		}
	})

	t.Run("配置费率生效且港股平仓只结算港币", func(t *testing.T) {
		var setting system.AppSystemSetting
		if err := db.First(&setting).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&setting).Update("config", `{"trade":{"buyCommission":0.01,"minCommission":0},"hkTrade":{"commission":0.002,"minCommission":0}}`).Error; err != nil {
			t.Fatal(err)
		}
		account := system.Customer{Phone: "19900000003", Balance: 5000, HKDBalance: 2000}
		if err := db.Create(&account).Error; err != nil {
			t.Fatal(err)
		}
		code, _ := save(http.MethodPost, map[string]any{
			"phone": account.Phone, "symbol": "001317.SZ", "cost_price": 10, "position_qty": 100,
		})
		if code != 200 {
			t.Fatal("自定义费率买入失败", code)
		}
		var actual system.Customer
		if err := db.First(&actual, account.ID).Error; err != nil {
			t.Fatal(err)
		}
		near(actual.Balance, 4790)
		position := system.TradePosition{
			CustomerID: account.ID, Symbol: "09889.HK", Currency: "HKD", StockName: "港币账务测试",
			QuantityBasis: positionbasis.Actual, Leverage: 5, PositionQty: 1000, AvailableQty: 1000,
			SettlementVerified: true, CostPrice: 2, TotalCost: 2000, Margin: 400,
			Status: system.StatusEnabled, BuyAt: time.Now().AddDate(0, 0, -10).Unix(),
		}
		if err := db.Create(&position).Error; err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/close", bytes.NewBufferString(fmt.Sprintf(`{"id":%d}`, position.ID)))
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		var envelope struct {
			Code int `json:"code"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil || envelope.Code != 200 {
			t.Fatal("港股平仓失败", recorder.Body.String(), err)
		}
		if err := db.First(&actual, account.ID).Error; err != nil {
			t.Fatal(err)
		}
		near(actual.Balance, 4790)
		// 现价3、1000股，返400本金及1000毛盈利，扣6佣金、3印花税、0.38其他费。
		near(actual.HKDBalance, 3390.62)
		var record system.TradeRecord
		if err := db.Where("customer_id = ? AND currency = ?", account.ID, "HKD").First(&record).Error; err != nil {
			t.Fatal(err)
		}
		near(record.Commission, 6)
		near(record.StampDuty, 3)
		near(record.TransferFee, 0.38)
		if record.RealizedProfit == nil {
			t.Fatal("港股平仓须保存净盈亏")
		}
		near(*record.RealizedProfit, 990.62)
	})
	t.Run("后台A股港股平仓净回款同样进入冻结", func(t *testing.T) {
		var setting system.AppSystemSetting
		if err := db.First(&setting).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&setting).Update("config", `{"recharge":{"sameDaySellWithdraw":true},"trade":{"sellCommission":0,"minCommission":0,"stampDuty":0,"transferFee":0},"hkTrade":{"commission":0,"minCommission":0,"stampDuty":0,"regulatoryFee":0,"tradingFee":0,"settlementFee":0}}`).Error; err != nil {
			t.Fatal(err)
		}
		for _, currency := range []string{"CNY", "HKD"} {
			account := system.Customer{Phone: "admin-sale-" + currency, Balance: 5000, FrozenBalance: 30, HKDBalance: 2000, HKDFrozenBalance: 40}
			if err := db.Create(&account).Error; err != nil {
				t.Fatal(err)
			}
			position := system.TradePosition{CustomerID: account.ID, Symbol: "001317.SZ", Currency: currency,
				QuantityBasis: positionbasis.Actual, Leverage: 5, PositionQty: 100, AvailableQty: 100, SettlementVerified: true,
				CostPrice: 50, TotalCost: 5000, Margin: 1000, Status: 1, BuyAt: time.Now().AddDate(0, 0, -10).Unix()}
			want := float64(1245)
			if currency == "HKD" {
				position.Symbol, position.PositionQty, position.AvailableQty = "09889.HK", 1000, 1000
				position.CostPrice, position.TotalCost, position.Margin = 2, 2000, 400
				want = 1400
			}
			if err := db.Create(&position).Error; err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, "/close", bytes.NewBufferString(fmt.Sprintf(`{"id":%d}`, position.ID)))
			request.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, request)
			var result struct {
				Code int `json:"code"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || result.Code != 200 {
				t.Fatal(recorder.Body.String(), err)
			}
			var actual system.Customer
			if err := db.First(&actual, account.ID).Error; err != nil {
				t.Fatal(err)
			}
			near(actual.Balance, account.Balance)
			near(actual.HKDBalance, account.HKDBalance)
			if currency == "CNY" {
				near(actual.FrozenBalance, account.FrozenBalance+want)
				near(actual.HKDFrozenBalance, account.HKDFrozenBalance)
			} else {
				near(actual.HKDFrozenBalance, account.HKDFrozenBalance+want)
				near(actual.FrozenBalance, account.FrozenBalance)
			}
			var freeze system.CustomerSaleFreeze
			if err := db.Where("customer_id = ?", account.ID).First(&freeze).Error; err != nil {
				t.Fatal(err)
			}
			near(freeze.Amount, want)
		}
	})
}
