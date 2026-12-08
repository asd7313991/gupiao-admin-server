package tradefees

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"api-server/db/pgdb/system"
)

type AStockSettings struct {
	BuyCommission  float64 `json:"buyCommission"`
	SellCommission float64 `json:"sellCommission"`
	MinCommission  float64 `json:"minCommission"`
	StampDuty      float64 `json:"stampDuty"`
	TransferFee    float64 `json:"transferFee"`
	ManagementFee  float64 `json:"managementFee"`
	MorningStart   string  `json:"morningStart"`
	MorningEnd     string  `json:"morningEnd"`
	AfternoonStart string  `json:"afternoonStart"`
	AfternoonEnd   string  `json:"afternoonEnd"`
	AllDay         bool    `json:"allDay"`
}

type HongKongSettings struct {
	Enabled        bool    `json:"enabled"`
	LocalCloseTest bool    `json:"localCloseTest"`
	Commission     float64 `json:"commission"`
	MinCommission  float64 `json:"minCommission"`
	StampDuty      float64 `json:"stampDuty"`
	RegulatoryFee  float64 `json:"regulatoryFee"`
	TradingFee     float64 `json:"tradingFee"`
	SettlementFee  float64 `json:"settlementFee"`
}

type Settings struct {
	Trade   AStockSettings   `json:"trade"`
	HKTrade HongKongSettings `json:"hkTrade"`
}

func Defaults() Settings {
	return Settings{
		Trade: AStockSettings{BuyCommission: 0.0003, SellCommission: 0.0003, MinCommission: 5, StampDuty: 0.0005, TransferFee: 0.0001},
		HKTrade: HongKongSettings{Commission: 0.00025, MinCommission: 15, StampDuty: 0.001,
			RegulatoryFee: 0.000027, TradingFee: 0.0000565, SettlementFee: 0.000042},
	}
}

func Parse(raw string) (Settings, error) {
	settings := Defaults()
	err := json.Unmarshal([]byte(raw), &settings)
	return settings, err
}

func (settings Settings) Validate(hongKong bool) error {
	rates := []float64{settings.Trade.BuyCommission, settings.Trade.SellCommission, settings.Trade.StampDuty, settings.Trade.TransferFee}
	minimum := settings.Trade.MinCommission
	if hongKong {
		rates = []float64{settings.HKTrade.Commission, settings.HKTrade.StampDuty, settings.HKTrade.RegulatoryFee, settings.HKTrade.TradingFee, settings.HKTrade.SettlementFee}
		minimum = settings.HKTrade.MinCommission
	}
	for _, rate := range rates {
		if math.IsNaN(rate) || math.IsInf(rate, 0) || rate < 0 || rate > 1 {
			return fmt.Errorf("交易费率配置无效")
		}
	}
	if math.IsNaN(minimum) || math.IsInf(minimum, 0) || minimum < 0 {
		return fmt.Errorf("最低佣金配置无效")
	}
	return nil
}

type Breakdown struct {
	Amount      float64
	Commission  float64
	TransferFee float64
	StampDuty   float64
	Total       float64
}

func Calculate(security system.StockSecurity, quantity float64, direction string, settings Settings) Breakdown {
	fees := Breakdown{Amount: money(security.LastPrice * quantity)}
	market := strings.ToUpper(strings.TrimSpace(security.Market + " " + security.Exchange + " " + security.Symbol))
	if strings.Contains(market, "HK") || strings.Contains(market, "港") {
		fees.Commission = commission(fees.Amount, settings.HKTrade.Commission, settings.HKTrade.MinCommission)
		fees.StampDuty = money(fees.Amount * settings.HKTrade.StampDuty)
		fees.TransferFee = money(fees.Amount * (settings.HKTrade.RegulatoryFee + settings.HKTrade.TradingFee + settings.HKTrade.SettlementFee))
	} else {
		rate := settings.Trade.BuyCommission
		if direction == "卖出" {
			rate = settings.Trade.SellCommission
		}
		fees.Commission = commission(fees.Amount, rate, settings.Trade.MinCommission)
		if strings.Contains(market, "SH") || strings.Contains(market, "沪") || strings.Contains(market, "上海") || direction == "卖出" {
			fees.TransferFee = money(fees.Amount * settings.Trade.TransferFee)
		}
		if direction == "卖出" {
			fees.StampDuty = money(fees.Amount * settings.Trade.StampDuty)
		}
	}
	fees.Total = fees.Commission + fees.TransferFee + fees.StampDuty
	return fees
}

func commission(amount, rate, minimum float64) float64 {
	if rate <= 0 {
		return 0
	}
	return money(math.Max(amount*rate, math.Max(0, minimum)))
}

func money(value float64) float64 { return math.Round(value*100) / 100 }
