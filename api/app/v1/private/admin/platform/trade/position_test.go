package trade

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"api-server/api/response"
	"api-server/db/pgdb/system"
	"api-server/util/positionbasis"
)

func TestPositionListIncludesCustomerIdentity(t *testing.T) {
	db, err := gorm.Open(postgres.Open("host=127.0.0.1 user=test dbname=test sslmode=disable"), &gorm.Config{
		DryRun: true, DisableAutomaticPing: true, SkipDefaultTransaction: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.Callback().Query().After("gorm:query").Register("test:position-identity", func(tx *gorm.DB) {
		sql := tx.Statement.SQL.String()
		for _, part := range []string{
			"trade_positions.*", "LEFT JOIN customers", "customers.deleted_at IS NULL",
			"AS customer_name", "AS customer_phone", "trade_positions.position_qty > 0",
			"customers.phone LIKE", "symbol LIKE", "stock_name LIKE",
			"trade_positions.status =", `"trade_positions"."deleted_at" IS NULL`, "trade_positions.id DESC",
		} {
			if !strings.Contains(sql, part) {
				t.Fatalf("持仓查询遗漏%s：%s", part, sql)
			}
		}
		if !reflect.DeepEqual(tx.Statement.Vars, []any{"%138%", "%TEST%", "%Test%", "1"}) {
			t.Fatalf("持仓组合筛选参数错误：%v", tx.Statement.Vars)
		}
		records := tx.Statement.Dest.(*[]positionRecord)
		*records = []positionRecord{{
			TradePosition: system.TradePosition{Model: gorm.Model{ID: 901}, CustomerID: 42, PositionQty: 100},
			CustomerName:  "测试客户", CustomerPhone: "138",
		}}
	}); err != nil {
		t.Fatal(err)
	}
	context, _ := gin.CreateTestContext(httptest.NewRecorder())
	context.Request = httptest.NewRequest("GET", "/?phone=138&symbol=TEST&stock_name=Test&status=1", nil)
	records, err := queryPositions(context, db)
	if err != nil || len(records) != 1 {
		t.Fatalf("读取持仓失败：%v %+v", err, records)
	}
	if records[0].ID != 901 || records[0].CustomerID != 42 || records[0].CustomerName != "测试客户" || records[0].PositionQty != 100 {
		t.Fatalf("持仓数据和客户身份必须保留：%+v", records[0])
	}
}

func TestPositionIdentityPreservesResponseSnapshot(t *testing.T) {
	margin := 200.0
	position := system.TradePosition{
		Model:      gorm.Model{ID: 901, UpdatedAt: time.Unix(1796350273, 0)},
		CustomerID: 42, Symbol: "TEST.SZ", QuantityBasis: 1, PositionQty: 100,
		SettlementVerified: true, UnsettledQty: 20, SellableAt: 1796350273,
		AvailableQty: 80, SettlementNotice: "交收提示", BaseMargin: 300, SupplementalMargin: &margin,
		CurrentPrice: 12, MarketValue: 1200, ProfitLoss: 100, ProfitRate: 10,
	}
	render := func(data any) map[string]any {
		t.Helper()
		recorder := httptest.NewRecorder()
		context, _ := gin.CreateTestContext(recorder)
		response.ReturnData(context, data)
		var body struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body.Data
	}
	original := render(position)
	enriched := render(positionWithIdentity(position, "测试客户", "138"))
	if enriched["customer_name"] != "测试客户" || enriched["customer_phone"] != "138" {
		t.Fatalf("客户信息未在顶层返回：%v", enriched)
	}
	delete(enriched, "customer_name")
	delete(enriched, "customer_phone")
	if !reflect.DeepEqual(original, enriched) {
		t.Fatalf("关联身份不能丢失交收或行情刷新后的字段：原%v，新%v", original, enriched)
	}
}

func TestCalculateForceCloseSettlement(t *testing.T) {
	position := system.TradePosition{PositionQty: 100, TotalCost: 1000, Margin: 1000, Leverage: 5}

	amount, realized, settlement := calculateForceCloseSettlement(position, 11)
	if amount != 1100 || realized != 500 || settlement != 1500 {
		t.Fatalf("盈利强平结算错误：成交额=%v，盈亏=%v，结算额=%v", amount, realized, settlement)
	}

	amount, realized, settlement = calculateForceCloseSettlement(position, 9)
	if amount != 900 || realized != -500 || settlement != 500 {
		t.Fatalf("亏损强平结算错误：成交额=%v，盈亏=%v，结算额=%v", amount, realized, settlement)
	}
}

func TestActualPositionSettlementAndValuation(t *testing.T) {
	position := system.TradePosition{QuantityBasis: 1, PositionQty: 1000, TotalCost: 10000, Margin: 2000, Leverage: 5}
	amount, realized, settlement := calculateForceCloseSettlement(position, 11)
	if amount != 11000 || realized != 1000 || settlement != 3000 {
		t.Fatalf("实际股数强平%v/%v/%v", amount, realized, settlement)
	}
	refreshPositionMarketValues(&position, 11)
	if position.MarketValue != 11000 || position.ProfitLoss != 1000 || position.ProfitRate != 10 {
		t.Fatalf("后台与客户端口径须一致%+v", position)
	}
}

func TestRefreshPositionMarketValues(t *testing.T) {
	position := system.TradePosition{PositionQty: 40000, CostPrice: 6.78, TotalCost: 271200, Leverage: 5}

	refreshPositionMarketValues(&position, 6.31)

	if position.CurrentPrice != 6.31 || position.MarketValue != 1262000 || position.ProfitLoss != -94000 || position.ProfitRate != -34.66 {
		t.Fatalf("实时持仓计算错误：%+v", position)
	}
}

func TestParseLivePositionQuotes(t *testing.T) {
	fields := make([]string, 4)
	fields[3] = "6.78"
	quotes := parseLivePositionQuotes(`v_sh600802="` + strings.Join(fields, "~") + `";`)
	if quotes["sh600802"] != 6.78 {
		t.Fatalf("实时行情解析错误：%v", quotes)
	}

}

func TestHongKongPositionQuoteSymbol(t *testing.T) {
	if got := positionQuoteSymbol("03774.HK"); got != "hk03774" {
		t.Fatalf("港股报价代码=%s", got)
	}
	position := system.TradePosition{PositionQty: 1000, TotalCost: 35500, Margin: 35500, Leverage: 1, Currency: "HKD"}
	amount, realized, settlement := calculateForceCloseSettlement(position, 36)
	if amount != 36000 || realized != 500 || settlement != 36000 {
		t.Fatalf("港币全额结算 amount=%v realized=%v settlement=%v", amount, realized, settlement)
	}
	position.Symbol, position.Leverage, position.Margin = "03774.HK", 5, 8000
	positionbasis.SetSupplementalMargin(&position, 900)
	amount, realized, settlement = calculateForceCloseSettlement(position, 36)
	if amount != 36000 || realized != 500 || settlement != 8500 {
		t.Fatalf("港股5倍强平只返7100本金+900追加+500盈亏：%v/%v/%v", amount, realized, settlement)
	}
}
