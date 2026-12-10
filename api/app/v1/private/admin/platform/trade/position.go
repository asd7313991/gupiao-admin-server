package trade

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"api-server/api/middleware"
	"api-server/api/response"
	"api-server/db/pgdb"
	"api-server/db/pgdb/system"
	"api-server/util/fundfreeze"
	"api-server/util/positionbasis"
	"api-server/util/positionsettlement"
	"api-server/util/tradefees"
)

type positionRecord struct {
	system.TradePosition
	CustomerName  string `json:"customer_name"`
	CustomerPhone string `json:"customer_phone"`
}

type positionResponse struct {
	gorm.Model
	CustomerID         uint     `json:"customer_id"`
	CustomerName       string   `json:"customer_name"`
	CustomerPhone      string   `json:"customer_phone"`
	QuantityBasis      uint     `json:"quantity_basis"`
	Symbol             string   `json:"symbol"`
	StockName          string   `json:"stock_name"`
	Currency           string   `json:"currency"`
	PositionQty        float64  `json:"position_qty"`
	AvailableQty       float64  `json:"available_qty"`
	SettlementVerified bool     `json:"settlement_verified"`
	UnsettledQty       float64  `json:"unsettled_qty"`
	SellableAt         int64    `json:"sellable_at"`
	SettlementNotice   string   `json:"settlement_notice,omitempty" gorm:"-"`
	CurrentPrice       float64  `json:"current_price"`
	CostPrice          float64  `json:"cost_price"`
	TotalCost          float64  `json:"total_cost"`
	Margin             float64  `json:"margin"`
	BaseMargin         float64  `json:"base_margin" gorm:"-"`
	SupplementalMargin *float64 `json:"supplemental_margin"`
	Leverage           float64  `json:"leverage"`
	MarginCallLevel    int      `json:"margin_call_level"`
	MarketValue        float64  `json:"market_value"`
	ProfitLoss         float64  `json:"profit_loss"`
	ProfitRate         float64  `json:"profit_rate"`
	Status             uint     `json:"status"`
	BuyAt              int64    `json:"buy_at"`
}

func positionWithIdentity(record system.TradePosition, name, phone string) positionResponse {
	return positionResponse{
		Model: record.Model, CustomerID: record.CustomerID, QuantityBasis: record.QuantityBasis,
		CustomerName: name, CustomerPhone: phone,
		Symbol: record.Symbol, StockName: record.StockName, Currency: record.Currency,
		PositionQty: record.PositionQty, AvailableQty: record.AvailableQty,
		SettlementVerified: record.SettlementVerified, UnsettledQty: record.UnsettledQty,
		SellableAt: record.SellableAt, SettlementNotice: record.SettlementNotice,
		CurrentPrice: record.CurrentPrice, CostPrice: record.CostPrice, TotalCost: record.TotalCost,
		Margin: record.Margin, BaseMargin: record.BaseMargin, SupplementalMargin: record.SupplementalMargin,
		Leverage: record.Leverage, MarginCallLevel: record.MarginCallLevel,
		MarketValue: record.MarketValue, ProfitLoss: record.ProfitLoss, ProfitRate: record.ProfitRate,
		Status: record.Status, BuyAt: record.BuyAt,
	}
}

func queryPositions(c *gin.Context, client *gorm.DB) ([]positionRecord, error) {
	var records []positionRecord
	db := client.Model(&system.TradePosition{}).
		Select("trade_positions.*, COALESCE(customers.name, '') AS customer_name, COALESCE(customers.phone, '') AS customer_phone").
		Joins("LEFT JOIN customers ON customers.id = trade_positions.customer_id AND customers.deleted_at IS NULL").
		Where("trade_positions.position_qty > 0").Order("trade_positions.id DESC")
	if phone := c.Query("phone"); phone != "" {
		db = db.Where("customers.phone LIKE ?", "%"+phone+"%")
	}
	if symbol := c.Query("symbol"); symbol != "" {
		db = db.Where("symbol LIKE ?", "%"+symbol+"%")
	}
	if name := c.Query("stock_name"); name != "" {
		db = db.Where("stock_name LIKE ?", "%"+name+"%")
	}
	if status := c.Query("status"); status != "" {
		db = db.Where("trade_positions.status = ?", status)
	}
	err := db.Find(&records).Error
	return records, err
}

func ListPositions(c *gin.Context) {
	records, err := queryPositions(c, pgdb.GetClient())
	if err != nil {
		response.ReturnError(c, response.DATA_LOSS, "查询持仓失败")
		return
	}
	items := make([]system.TradePosition, len(records))
	for index := range records {
		items[index] = records[index].TradePosition
	}
	if err := positionsettlement.AutoReconcileLegacyPositions(pgdb.GetClient(), items, time.Now()); err != nil {
		response.ReturnError(c, response.DATA_LOSS, "自动核对持仓交收失败")
		return
	}
	livePrices, err := fetchLivePositionPrices(items)
	if err != nil {
		response.ReturnError(c, response.UNAVAILABLE, "读取实时持仓行情失败，请稍后重试")
		return
	}
	result := make([]positionResponse, len(items))
	for index := range items {
		items[index].AvailableQty, items[index].SettlementNotice = positionsettlement.Preview(items[index], time.Now())
		_, supplemental := positionbasis.MarginParts(items[index])
		positionbasis.SetSupplementalMargin(&items[index], supplemental)
		if price, exists := livePrices[items[index].Symbol]; exists {
			refreshPositionMarketValues(&items[index], price)
		}
		result[index] = positionWithIdentity(items[index], records[index].CustomerName, records[index].CustomerPhone)
	}
	response.ReturnData(c, result)
}

func fetchLivePositionPrices(positions []system.TradePosition) (map[string]float64, error) {
	symbolToPosition := make(map[string]string)
	symbols := make([]string, 0, len(positions))
	for _, position := range positions {
		symbol := positionQuoteSymbol(position.Symbol)
		if symbol == "" {
			continue
		}
		if _, exists := symbolToPosition[symbol]; !exists {
			symbolToPosition[symbol] = position.Symbol
			symbols = append(symbols, symbol)
		}
	}
	prices := make(map[string]float64)
	client := &http.Client{Timeout: 8 * time.Second}
	for start := 0; start < len(symbols); start += 100 {
		end := start + 100
		if end > len(symbols) {
			end = len(symbols)
		}
		request, err := http.NewRequest(http.MethodGet, "https://qt.gtimg.cn/q="+url.QueryEscape(strings.Join(symbols[start:end], ",")), nil)
		if err != nil {
			return nil, err
		}
		request.Header.Set("User-Agent", "Mozilla/5.0")
		request.Header.Set("Referer", "https://gu.qq.com/")
		result, err := client.Do(request)
		if err != nil {
			return nil, err
		}
		if result.StatusCode != http.StatusOK {
			result.Body.Close()
			return nil, fmt.Errorf("实时行情响应状态异常：%d", result.StatusCode)
		}
		reader := transform.NewReader(result.Body, simplifiedchinese.GBK.NewDecoder())
		body, readErr := io.ReadAll(reader)
		result.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		for quoteSymbol, price := range parseLivePositionQuotes(string(body)) {
			if positionSymbol, exists := symbolToPosition[quoteSymbol]; exists {
				prices[positionSymbol] = price
			}
		}
	}
	return prices, nil
}

func positionQuoteSymbol(symbol string) string {
	parts := strings.Split(strings.ToUpper(strings.TrimSpace(symbol)), ".")
	if len(parts) != 2 || parts[0] == "" {
		return ""
	}
	switch parts[1] {
	case "SH":
		return "sh" + parts[0]
	case "SZ":
		return "sz" + parts[0]
	case "BJ":
		return "bj" + parts[0]
	case "HK":
		return "hk" + parts[0]
	default:
		return ""
	}
}

func parseLivePositionQuotes(body string) map[string]float64 {
	prices := make(map[string]float64)
	for _, line := range strings.Split(body, ";") {
		separator := strings.Index(line, "=")
		if separator <= 2 {
			continue
		}
		quoteSymbol := strings.TrimPrefix(line[:separator], "v_")
		fields := strings.Split(strings.Trim(line[separator+1:], `"`), "~")
		if len(fields) < 4 {
			continue
		}
		price, err := strconv.ParseFloat(fields[3], 64)
		if err == nil && price > 0 {
			prices[quoteSymbol] = price
		}
	}
	return prices
}

func refreshPositionMarketValues(position *system.TradePosition, price float64) {
	totalCost := position.TotalCost
	if totalCost <= 0 {
		totalCost = position.PositionQty * position.CostPrice
	}
	position.CurrentPrice = price
	valued := *position
	valued.TotalCost = totalCost
	position.MarketValue, position.ProfitLoss, position.ProfitRate = positionbasis.Values(valued, price)
	position.ProfitRate = 0
	if totalCost > 0 {
		position.ProfitRate = roundPositionMoney(position.ProfitLoss / totalCost * 100)
	}
}

func SavePosition(c *gin.Context) {
	var input struct {
		system.TradePosition
		RecordChange      bool    `json:"record_change"`
		Phone             string  `json:"phone"`
		ConfirmSettlement bool    `json:"confirm_settlement"`
		PendingQuantity   float64 `json:"pending_quantity"`
		PendingBuyAt      int64   `json:"pending_buy_at"`
	}
	if !middleware.CheckParam(&input, c) || input.Symbol == "" {
		response.ReturnError(c, response.INVALID_ARGUMENT, "证券代码为必填项")
		return
	}
	if input.ID == 0 {
		if input.PositionQty <= 0 || math.IsNaN(input.PositionQty) || math.IsInf(input.PositionQty, 0) ||
			math.Trunc(input.PositionQty) != input.PositionQty || input.CostPrice <= 0 ||
			math.IsNaN(input.CostPrice) || math.IsInf(input.CostPrice, 0) {
			response.ReturnError(c, response.INVALID_ARGUMENT, "持仓股数须为正整数，每股成本须为有效正数")
			return
		}
		phone := strings.TrimSpace(input.Phone)
		if phone == "" {
			response.ReturnError(c, response.INVALID_ARGUMENT, "手机号为必填项")
			return
		}

		var customer system.Customer
		if err := pgdb.GetClient().Where("phone = ?", phone).First(&customer).Error; err != nil {
			if err == gorm.ErrRecordNotFound {
				response.ReturnError(c, response.NOT_FOUND, "客户不存在")
				return
			}
			response.ReturnError(c, response.DATA_LOSS, "查询客户失败")
			return
		}

		var security system.StockSecurity
		if err := pgdb.GetClient().
			Where("code IN ? OR symbol IN ?", securityLookupValues(input.Symbol), securityLookupValues(input.Symbol)).
			First(&security).Error; err != nil {
			if err == gorm.ErrRecordNotFound {
				response.ReturnError(c, response.NOT_FOUND, "证券不存在")
				return
			}
			response.ReturnError(c, response.DATA_LOSS, "查询证券失败")
			return
		}

		input.CustomerID = customer.ID
		input.Symbol = security.Symbol
		input.StockName = security.Name
		input.Currency = "CNY"
		if strings.HasSuffix(security.Symbol, ".HK") {
			response.ReturnError(c, response.FAILED_PRECONDITION, "港股持仓请通过港币模拟买卖建立，不支持手工新增")
			return
		}
		input.AvailableQty = input.PositionQty
		input.CurrentPrice = security.LastPrice
		if input.CurrentPrice <= 0 {
			input.CurrentPrice = input.CostPrice
		}
		input.Leverage = positionbasis.FinancingLeverage
	}
	if input.BuyAt == 0 && input.ID == 0 {
		input.BuyAt = time.Now().Unix()
	}
	input.TradePosition.TotalCost = input.PositionQty * input.CostPrice
	if input.Leverage < 1 {
		input.Leverage = 5
	}
	if input.ID == 0 {
		input.QuantityBasis = positionbasis.Actual
		input.TotalCost = roundPositionMoney(input.TotalCost)
		input.Status = system.StatusEnabled
	}
	if input.ID == 0 {
		input.TradePosition.Margin = positionbasis.BuyMargin(input.TotalCost, input.Leverage, input.QuantityBasis)
		if input.Margin <= 0 || math.IsNaN(input.TotalCost) || math.IsInf(input.TotalCost, 0) {
			response.ReturnError(c, response.INVALID_ARGUMENT, "买入本金或总成本无效，请核对股数和每股成本")
			return
		}
	}
	if input.ID == 0 {
		positionbasis.SetSupplementalMargin(&input.TradePosition, 0)
	}
	input.TradePosition.MarketValue, input.TradePosition.ProfitLoss, input.TradePosition.ProfitRate = positionbasis.Values(input.TradePosition, input.CurrentPrice)
	if input.TradePosition.TotalCost != 0 {
		input.TradePosition.ProfitRate = input.ProfitLoss / input.TotalCost * 100
	}
	if input.Status == 0 {
		input.Status = system.StatusEnabled
	}
	if input.ID == 0 {
		// 新建手工持仓也按填写的买入日期执行T+1，不接受客户端提交的交收字段。
		if err := positionsettlement.Confirm(&input.TradePosition, input.PositionQty, input.BuyAt, time.Now()); err != nil {
			response.ReturnError(c, response.INVALID_ARGUMENT, err.Error())
			return
		}
		var rejection string
		var tradeRecordID uint
		err := pgdb.GetClient().Transaction(func(tx *gorm.DB) error {
			var lockedCustomer system.Customer
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&lockedCustomer, input.CustomerID).Error; err != nil {
				return err
			}
			security := system.StockSecurity{Symbol: input.Symbol, LastPrice: input.CostPrice}
			fees, err := configuredPositionFees(tx, security, input.PositionQty, "买入")
			if err != nil {
				return err
			}
			debit := roundPositionMoney(input.Margin + fees.Total)
			if lockedCustomer.Balance < debit {
				rejection = fmt.Sprintf("余额不足，新增持仓需本金及费用 %.2f 元，还需 %.2f 元", debit, debit-lockedCustomer.Balance)
				return errors.New(rejection)
			}
			lockedCustomer.Balance = roundPositionMoney(lockedCustomer.Balance - debit)
			if err := tx.Save(&lockedCustomer).Error; err != nil {
				return err
			}
			record := system.TradeRecord{
				CustomerID: input.CustomerID, Symbol: input.Symbol, StockName: input.StockName, Currency: "CNY",
				QuantityBasis: input.QuantityBasis, Leverage: input.Leverage, Direction: "买入",
				TradePrice: input.CostPrice, Quantity: input.PositionQty, Amount: fees.Amount,
				Commission: fees.Commission, StampDuty: fees.StampDuty, TransferFee: fees.TransferFee,
				TradeAt: input.BuyAt, Remark: "买入成交",
			}
			if err := tx.Create(&record).Error; err != nil {
				return err
			}
			tradeRecordID = record.ID
			if err := tx.Create(&system.CustomerFundRecord{
				CustomerID: input.CustomerID, Type: "买入成交", Direction: "扣款", Currency: "CNY",
				Amount: debit, Balance: lockedCustomer.Balance,
				Remark: fmt.Sprintf("%s %s 买入 %.0f 股；本金 %.2f，佣金 %.2f，印花税 %.2f，过户费 %.2f；成交记录 %d",
					input.StockName, input.Symbol, input.PositionQty, input.Margin, fees.Commission, fees.StampDuty, fees.TransferFee, record.ID),
			}).Error; err != nil {
				return err
			}
			var existing []system.TradePosition
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("customer_id = ? AND symbol = ? AND position_qty > 0", input.CustomerID, input.Symbol).
				Order("id ASC").
				Find(&existing).Error; err != nil {
				return err
			}
			merged, duplicateIDs, shouldMerge, err := mergeManualPositions(existing, input.TradePosition, time.Now())
			if err != nil {
				rejection = err.Error()
				return err
			}
			if !shouldMerge {
				if err := tx.Create(&input.TradePosition).Error; err != nil {
					return err
				}
				return nil
			}
			if err := tx.Save(&merged).Error; err != nil {
				return err
			}
			for _, id := range duplicateIDs {
				if err := tx.Delete(&system.TradePosition{}, id).Error; err != nil {
					return err
				}
			}
			input.TradePosition = merged
			return nil
		})
		if rejection != "" {
			response.ReturnError(c, response.FAILED_PRECONDITION, rejection)
			return
		}
		if err != nil {
			response.ReturnError(c, response.DATA_LOSS, "新增持仓失败")
			return
		}
		zap.L().Info("买入成交", zap.String("source", "admin_position"),
			zap.Uint("operator_id", middleware.GetCurrentUserID(c)), zap.Uint("customer_id", input.CustomerID),
			zap.Uint("position_id", input.ID), zap.Uint("trade_record_id", tradeRecordID))
	} else {
		var rejection string
		err := pgdb.GetClient().Transaction(func(tx *gorm.DB) error {
			var snapshot system.TradePosition
			if err := tx.Select("id", "customer_id").First(&snapshot, input.ID).Error; err != nil {
				return err
			}
			var customer system.Customer
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&customer, snapshot.CustomerID).Error; err != nil {
				return err
			}
			var existing system.TradePosition
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&existing, input.ID).Error; err != nil {
				return err
			}
			if strings.HasSuffix(existing.Symbol, ".HK") || strings.HasSuffix(input.Symbol, ".HK") {
				rejection = "港股持仓请通过模拟买卖调整，不能直接覆盖账务"
				return fmt.Errorf("%s", rejection)
			}
			if input.CustomerID != existing.CustomerID || input.Symbol != existing.Symbol || input.Currency != existing.Currency || input.Leverage != existing.Leverage {
				rejection = "已有持仓的账户、证券、币种或孖展变更需专用转换，普通编辑不能修改"
				return fmt.Errorf("%s", rejection)
			}
			before, err := json.Marshal(existing)
			if err != nil {
				return err
			}
			if input.ConfirmSettlement {
				var pendingOrders int64
				if err := tx.Model(&system.LimitOrder{}).Where("customer_id = ? AND symbol = ? AND direction = ? AND status = ?", existing.CustomerID, existing.Symbol, "卖出", "pending").Count(&pendingOrders).Error; err != nil {
					return err
				}
				if pendingOrders > 0 {
					rejection = "请先撤销该股票的待成交卖单，再核对交收数量"
					return fmt.Errorf("%s", rejection)
				}
				if err := positionsettlement.Confirm(&input.TradePosition, input.PendingQuantity, input.PendingBuyAt, time.Now()); err != nil {
					rejection = err.Error()
					return err
				}
			} else {
				if input.PositionQty != existing.PositionQty || input.BuyAt != existing.BuyAt {
					rejection = "修改持仓股数或买入日期必须同时核对T+1交收数量"
					return fmt.Errorf("%s", rejection)
				}
				if existing.SettlementVerified {
					if err := positionsettlement.Refresh(&existing, time.Now()); err != nil {
						rejection = err.Error()
						return err
					}
				}
				input.SettlementVerified, input.UnsettledQty, input.SellableAt = existing.SettlementVerified, existing.UnsettledQty, existing.SellableAt
				input.AvailableQty = existing.AvailableQty
			}
			input.QuantityBasis, input.CreatedAt = existing.QuantityBasis, existing.CreatedAt
			input.MarginCallLevel = existing.MarginCallLevel
			input.Margin = roundPositionMoney(existing.Margin +
				positionbasis.BuyMargin(input.TotalCost, input.Leverage, input.QuantityBasis) -
				positionbasis.BuyMargin(existing.TotalCost, existing.Leverage, existing.QuantityBasis))
			if input.Margin < 0 {
				rejection = "担保金异常，请先核对资金"
				return fmt.Errorf("%s", rejection)
			}
			_, supplemental := positionbasis.MarginParts(existing)
			positionbasis.SetSupplementalMargin(&input.TradePosition, supplemental)
			input.MarketValue, input.ProfitLoss, input.ProfitRate = positionbasis.Values(input.TradePosition, input.CurrentPrice)
			if err := tx.Save(&input.TradePosition).Error; err != nil {
				return err
			}
			if input.ConfirmSettlement {
				after, err := json.Marshal(input.TradePosition)
				if err != nil {
					return err
				}
				return tx.Create(&system.PositionSettlementReview{PositionID: input.ID, ReviewerID: middleware.GetCurrentUserID(c), Before: string(before), After: string(after)}).Error
			}
			return nil
		})
		if rejection != "" {
			response.ReturnError(c, response.FAILED_PRECONDITION, rejection)
			return
		}
		if err != nil {
			response.ReturnError(c, response.DATA_LOSS, "修改持仓失败")
			return
		}
		zap.L().Info("持仓调整", zap.String("source", "admin_position"),
			zap.Uint("operator_id", middleware.GetCurrentUserID(c)), zap.Uint("customer_id", input.CustomerID),
			zap.Uint("position_id", input.ID))
	}
	response.ReturnData(c, input.TradePosition)
}

func mergeManualPositions(existing []system.TradePosition, incoming system.TradePosition, now time.Time) (system.TradePosition, []uint, bool, error) {
	compatible := make([]system.TradePosition, 0, len(existing))
	for _, position := range existing {
		if position.CustomerID != incoming.CustomerID || position.Symbol != incoming.Symbol || position.PositionQty <= 0 {
			continue
		}
		if position.Currency != incoming.Currency ||
			position.QuantityBasis != incoming.QuantityBasis ||
			positionbasis.Leverage(position) != positionbasis.Leverage(incoming) ||
			position.Status != system.StatusEnabled {
			return system.TradePosition{}, nil, false, errors.New("该客户已有同一股票但持仓口径或孖展不同，请先核对或转换后再新增")
		}
		compatible = append(compatible, position)
	}
	if len(compatible) == 0 {
		return incoming, nil, false, nil
	}
	sort.Slice(compatible, func(i, j int) bool {
		return compatible[i].ID < compatible[j].ID
	})

	merged := compatible[0]
	duplicateIDs := make([]uint, 0, len(compatible)-1)
	var totalQuantity, totalCost, totalMargin, totalSupplemental float64
	var availableQuantity, unsettledQuantity float64
	var sellableAt int64
	buyAt := incoming.BuyAt
	marginCallLevel := incoming.MarginCallLevel
	allSettlementVerified := incoming.SettlementVerified

	positions := append(compatible, incoming)
	for _, position := range positions {
		if position.PositionQty <= 0 || math.IsNaN(position.PositionQty) || math.IsInf(position.PositionQty, 0) {
			return system.TradePosition{}, nil, false, errors.New("已有持仓股数异常，暂不能自动合并")
		}
		positionCost := position.TotalCost
		if positionCost == 0 {
			positionCost = position.PositionQty * position.CostPrice
		}
		if positionCost < 0 || math.IsNaN(positionCost) || math.IsInf(positionCost, 0) ||
			position.Margin < 0 || math.IsNaN(position.Margin) || math.IsInf(position.Margin, 0) {
			return system.TradePosition{}, nil, false, errors.New("已有持仓成本或担保金异常，暂不能自动合并")
		}

		totalQuantity += position.PositionQty
		totalCost += positionCost
		totalMargin += position.Margin
		_, supplemental := positionbasis.MarginParts(position)
		if supplemental < 0 || math.IsNaN(supplemental) || math.IsInf(supplemental, 0) {
			return system.TradePosition{}, nil, false, errors.New("已有持仓追加担保金异常，暂不能自动合并")
		}
		totalSupplemental += supplemental
		if position.MarginCallLevel > marginCallLevel {
			marginCallLevel = position.MarginCallLevel
		}
		if position.BuyAt > 0 && (buyAt == 0 || position.BuyAt < buyAt) {
			buyAt = position.BuyAt
		}

		if !position.SettlementVerified {
			allSettlementVerified = false
			continue
		}
		if err := positionsettlement.Refresh(&position, now); err != nil {
			return system.TradePosition{}, nil, false, err
		}
		if math.Abs(position.AvailableQty+position.UnsettledQty-position.PositionQty) > 0.000001 {
			return system.TradePosition{}, nil, false, errors.New("已有持仓交收数量异常，请先核对T+1交收信息")
		}
		availableQuantity += position.AvailableQty
		unsettledQuantity += position.UnsettledQty
		if position.UnsettledQty > 0 && position.SellableAt > sellableAt {
			sellableAt = position.SellableAt
		}
	}

	merged.CustomerID = incoming.CustomerID
	merged.Symbol = incoming.Symbol
	merged.StockName = incoming.StockName
	merged.Currency = incoming.Currency
	merged.QuantityBasis = incoming.QuantityBasis
	merged.Leverage = incoming.Leverage
	merged.Status = system.StatusEnabled
	merged.PositionQty = totalQuantity
	merged.TotalCost = roundPositionMoney(totalCost)
	merged.CostPrice = merged.TotalCost / totalQuantity
	merged.CurrentPrice = incoming.CurrentPrice
	merged.Margin = roundPositionMoney(totalMargin)
	merged.MarginCallLevel = marginCallLevel
	merged.BuyAt = buyAt
	if allSettlementVerified {
		merged.SettlementVerified = true
		merged.AvailableQty = availableQuantity
		merged.UnsettledQty = unsettledQuantity
		if unsettledQuantity > 0 {
			merged.SellableAt = sellableAt
		} else {
			merged.SellableAt = 0
		}
	} else {
		merged.SettlementVerified = false
		merged.AvailableQty = 0
		merged.UnsettledQty = 0
		merged.SellableAt = 0
	}
	positionbasis.SetSupplementalMargin(&merged, roundPositionMoney(totalSupplemental))
	merged.MarketValue, merged.ProfitLoss, merged.ProfitRate = positionbasis.Values(merged, merged.CurrentPrice)
	if merged.TotalCost > 0 {
		merged.ProfitRate = roundPositionMoney(merged.ProfitLoss / merged.TotalCost * 100)
	}
	for _, position := range compatible[1:] {
		duplicateIDs = append(duplicateIDs, position.ID)
	}
	return merged, duplicateIDs, true, nil
}

func securityLookupValues(value string) []string {
	normalized := strings.ToUpper(strings.TrimSpace(value))
	if normalized == "" {
		return nil
	}

	values := []string{normalized}
	if len(normalized) == 8 && (strings.HasPrefix(normalized, "SH") || strings.HasPrefix(normalized, "SZ")) {
		values = append(values, normalized[2:]+"."+normalized[:2])
	}
	return values
}

func DeletePosition(c *gin.Context) {
	var input struct {
		ID uint `json:"id"`
	}
	if !middleware.CheckParam(&input, c) || input.ID == 0 {
		response.ReturnError(c, response.INVALID_ARGUMENT, "持仓 ID 无效")
		return
	}
	var position system.TradePosition
	if err := pgdb.GetClient().First(&position, input.ID).Error; err != nil {
		response.ReturnError(c, response.NOT_FOUND, "持仓不存在")
		return
	}
	if strings.HasSuffix(position.Symbol, ".HK") {
		response.ReturnError(c, response.FAILED_PRECONDITION, "港股请通过卖出或强平结算，不支持直接删除")
		return
	}
	if err := pgdb.GetClient().Delete(&system.TradePosition{}, input.ID).Error; err != nil {
		response.ReturnError(c, response.DATA_LOSS, "删除持仓失败")
		return
	}
	response.ReturnData(c, nil)
}

func ForceClosePosition(c *gin.Context) {
	var input struct {
		ID uint `json:"id"`
	}
	if !middleware.CheckParam(&input, c) || input.ID == 0 {
		response.ReturnError(c, response.INVALID_ARGUMENT, "持仓 ID 无效")
		return
	}

	var result struct {
		ID           uint    `json:"id"`
		CustomerID   uint    `json:"customer_id"`
		Symbol       string  `json:"symbol"`
		Price        float64 `json:"price"`
		Quantity     float64 `json:"quantity"`
		Amount       float64 `json:"amount"`
		Realized     float64 `json:"realized"`
		BalanceAfter float64 `json:"balance_after"`
	}
	var rejection string
	var tradeRecordID uint
	err := pgdb.GetClient().Transaction(func(tx *gorm.DB) error {
		var snapshot system.TradePosition
		if err := tx.Select("id", "customer_id").First(&snapshot, input.ID).Error; err != nil {
			return err
		}
		var customer system.Customer
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&customer, snapshot.CustomerID).Error; err != nil {
			return err
		}
		var position system.TradePosition
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&position, input.ID).Error; err != nil {
			return err
		}
		if position.PositionQty <= 0 || position.Status != system.StatusEnabled {
			rejection = "该持仓已关闭，无需重复强平"
			return nil
		}
		if err := positionsettlement.Refresh(&position, time.Now()); err != nil {
			rejection = err.Error()
			return nil
		}
		if !positionsettlement.HongKong(position) && position.UnsettledQty > 0 {
			rejection = "A股含未到下一个交易日的股数，暂不能全部强平"
			return nil
		}
		var security system.StockSecurity
		if err := tx.Where("symbol = ?", position.Symbol).First(&security).Error; err != nil {
			return err
		}
		if security.LastPrice <= 0 || math.IsNaN(security.LastPrice) || math.IsInf(security.LastPrice, 0) {
			rejection = "证券当前价格无效，无法强平"
			return nil
		}

		price := security.LastPrice
		quantity := position.PositionQty
		amount, realized, settlement := calculateForceCloseSettlement(position, price)
		fees, err := configuredPositionFees(tx, security, quantity, "卖出")
		if err != nil {
			return err
		}
		realized = roundPositionMoney(realized - fees.Total)
		settlement = roundPositionMoney(settlement - fees.Total)
		hongKong := strings.HasSuffix(position.Symbol, ".HK")
		balance := &customer.Balance
		if hongKong {
			if position.Currency != "HKD" || (position.Leverage != 1 && !positionbasis.IsFinanced(position)) {
				return fmt.Errorf("港股持仓币种或孖展异常")
			}
			balance = &customer.HKDBalance
		}
		freeze, err := fundfreeze.SaleEnabled(tx)
		if err != nil {
			return err
		}
		closedAt := time.Now().Unix()
		currency := "CNY"
		if hongKong {
			currency = "HKD"
		}
		if err := fundfreeze.SettleSale(tx, &customer, currency, position.Symbol, settlement, time.Unix(closedAt, 0), freeze); err != nil {
			return err
		}
		if !hongKong && realized >= 0 {
			customer.TotalProfit = roundPositionMoney(customer.TotalProfit + realized)
		} else if !hongKong {
			customer.TotalLoss = roundPositionMoney(customer.TotalLoss - realized)
		}
		if err := tx.Model(&system.LimitOrder{}).
			Where("customer_id = ? AND symbol = ? AND direction = ? AND status = ? AND deleted_at IS NULL", customer.ID, position.Symbol, "卖出", "pending").
			Updates(map[string]any{"status": "cancelled", "cancelled_at": closedAt, "frozen_quantity": 0}).Error; err != nil {
			return err
		}
		record := system.TradeRecord{QuantityBasis: position.QuantityBasis, Leverage: positionbasis.Leverage(position), CustomerID: customer.ID, Symbol: position.Symbol, StockName: position.StockName, Currency: position.Currency, Direction: "卖出", TradePrice: price, Quantity: quantity, Amount: amount,
			Commission: fees.Commission, StampDuty: fees.StampDuty, TransferFee: fees.TransferFee,
			Remark: "卖出成交", TradeAt: closedAt}
		cost := position.TotalCost
		record.RealizedProfit, record.RealizedCost = &realized, &cost
		if err := tx.Create(&record).Error; err != nil {
			return err
		}
		tradeRecordID = record.ID
		fundDirection := "入账"
		fundAmount := settlement
		if fundAmount < 0 {
			fundDirection = "出账"
			fundAmount = -fundAmount
		}
		if err := tx.Create(&system.CustomerFundRecord{CustomerID: customer.ID, Type: "卖出成交", Direction: fundDirection, Currency: position.Currency, Amount: roundPositionMoney(fundAmount), Balance: *balance,
			Remark: fmt.Sprintf("%s %s 按当前价 %.4f 卖出 %.0f 股；佣金 %.2f，印花税 %.2f，其他费 %.2f；成交记录 %d",
				position.StockName, position.Symbol, price, quantity, fees.Commission, fees.StampDuty, fees.TransferFee, record.ID)}).Error; err != nil {
			return err
		}
		position.PositionQty, position.AvailableQty = 0, 0
		position.TotalCost, position.Margin, position.MarketValue = 0, 0, 0
		positionbasis.SetSupplementalMargin(&position, 0)
		position.CostPrice, position.ProfitLoss, position.ProfitRate = 0, 0, 0
		position.CurrentPrice, position.Status = price, system.StatusDisabled
		if err := tx.Save(&customer).Error; err != nil {
			return err
		}
		if err := tx.Save(&position).Error; err != nil {
			return err
		}
		result.ID, result.CustomerID, result.Symbol = position.ID, customer.ID, position.Symbol
		result.Price, result.Quantity, result.Amount = price, quantity, amount
		result.Realized, result.BalanceAfter = realized, *balance
		return nil
	})
	if rejection != "" {
		response.ReturnError(c, response.FAILED_PRECONDITION, rejection)
		return
	}
	if err == gorm.ErrRecordNotFound {
		response.ReturnError(c, response.NOT_FOUND, "持仓、客户或证券不存在")
		return
	}
	if err != nil {
		response.ReturnError(c, response.DATA_LOSS, "强平失败，请稍后重试")
		return
	}
	zap.L().Info("卖出成交", zap.String("source", "admin_position"),
		zap.Uint("operator_id", middleware.GetCurrentUserID(c)), zap.Uint("customer_id", result.CustomerID),
		zap.Uint("position_id", result.ID), zap.Uint("trade_record_id", tradeRecordID))
	response.ReturnData(c, result)
}

func calculateForceCloseSettlement(position system.TradePosition, price float64) (amount, realized, settlement float64) {
	amount = roundPositionMoney(price * position.PositionQty)
	realized = roundPositionMoney((amount - position.TotalCost) * positionbasis.Multiplier(position))
	settlement = roundPositionMoney(position.Margin + realized)
	return amount, realized, settlement
}

func configuredPositionFees(tx *gorm.DB, security system.StockSecurity, quantity float64, direction string) (tradefees.Breakdown, error) {
	var row system.AppSystemSetting
	if err := tx.First(&row).Error; err != nil {
		return tradefees.Breakdown{}, fmt.Errorf("读取交易费用配置失败：%w", err)
	}
	settings, err := tradefees.Parse(row.Config)
	if err != nil {
		return tradefees.Breakdown{}, fmt.Errorf("解析交易费用配置失败：%w", err)
	}
	if err := settings.Validate(strings.HasSuffix(security.Symbol, ".HK")); err != nil {
		return tradefees.Breakdown{}, err
	}
	return tradefees.Calculate(security, quantity, direction, settings), nil
}

func roundPositionMoney(value float64) float64 {
	return math.Round(value*100) / 100
}
