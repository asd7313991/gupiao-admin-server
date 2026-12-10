package fundfreeze

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"api-server/db/pgdb/system"
	"api-server/util/positionsettlement"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const maxExactCents = 9007199254740991

type ReleaseMode string

const (
	Anytime  ReleaseMode = "anytime"
	Weekdays ReleaseMode = "weekdays"
	Calendar ReleaseMode = "calendar"
)

var beijing = time.FixedZone("Asia/Shanghai", 8*60*60)

// 香港证券市场按公众假期休市；圣诞、新年及农历新年前夕的半日市仍算交易日。
// https://www.hkex.com.hk/-/media/HKEX-Market/Services/Circulars-and-Notices/Participant-and-Members-Circulars/SEHK/2025/ce_SEHK_CT_075_2025.pdf
// https://www.gov.hk/en/about/abouthk/holiday/2027.htm
var hongKongHolidays = map[int][]string{
	2026: {"2026-01-01", "2026-02-17", "2026-02-18", "2026-02-19", "2026-04-03", "2026-04-06", "2026-04-07",
		"2026-05-01", "2026-05-25", "2026-06-19", "2026-07-01", "2026-10-01", "2026-10-19", "2026-12-25"},
	2027: {"2027-01-01", "2027-02-08", "2027-02-09", "2027-03-26", "2027-03-29", "2027-04-05", "2027-05-13",
		"2027-06-09", "2027-07-01", "2027-09-16", "2027-10-01", "2027-10-08", "2027-12-27"},
}

func NextReleaseAt(now time.Time, currency string) (int64, error) {
	if currency == "CNY" {
		day, err := positionsettlement.NextTradingDay(now)
		if err != nil {
			return 0, fmt.Errorf("无法确定卖出资金解冻交易日: %w", err)
		}
		return day.Unix(), nil
	}
	if currency != "HKD" {
		return 0, fmt.Errorf("资金币种必须是CNY或HKD")
	}
	local := now.In(beijing)
	day := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, beijing)
	for {
		holidays, ok := hongKongHolidays[day.Year()]
		if !ok {
			return 0, fmt.Errorf("港股%d年交易日历尚未维护，无法确定卖出资金解冻日期", day.Year())
		}
		closed := day.Weekday() == time.Saturday || day.Weekday() == time.Sunday
		for _, date := range holidays {
			closed = closed || day.Format(time.DateOnly) == date
		}
		if !closed {
			return day.Unix(), nil
		}
		day = day.AddDate(0, 0, 1)
	}
}

func parseReleaseMode(config string, existing bool) (ReleaseMode, error) {
	var settings struct {
		Recharge struct {
			Mode   json.RawMessage `json:"saleFundsReleaseMode"`
			Legacy bool            `json:"sameDaySellWithdraw"`
		} `json:"recharge"`
	}
	if err := json.Unmarshal([]byte(config), &settings); err != nil {
		return "", err
	}
	if len(settings.Recharge.Mode) == 0 {
		if existing || settings.Recharge.Legacy {
			return Calendar, nil
		}
		return Anytime, nil
	}
	var mode ReleaseMode
	if err := json.Unmarshal(settings.Recharge.Mode, &mode); err != nil {
		return "", fmt.Errorf("提现方式必须选择随时、工作日或市场日历")
	}
	switch mode {
	case Anytime, Weekdays, Calendar:
		return mode, nil
	default:
		return "", fmt.Errorf("提现方式必须选择随时、工作日或市场日历")
	}
}

func ParseSaleReleaseMode(config string) (ReleaseMode, error) {
	return parseReleaseMode(config, false)
}

func loadReleaseMode(tx *gorm.DB, existing bool) (ReleaseMode, error) {
	var row system.AppSystemSetting
	if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).First(&row).Error; err != nil {
		return "", err
	}
	return parseReleaseMode(row.Config, existing)
}

func SaleEnabled(tx *gorm.DB) (bool, error) {
	mode, err := loadReleaseMode(tx, false)
	return mode != Anytime, err
}

func ReleaseAtFor(mode ReleaseMode, now time.Time, currency string) (int64, error) {
	if currency != "CNY" && currency != "HKD" {
		return 0, fmt.Errorf("资金币种必须是CNY或HKD")
	}
	switch mode {
	case Anytime:
		return now.Unix(), nil
	case Calendar:
		return NextReleaseAt(now, currency)
	case Weekdays:
		local := now.In(beijing)
		day := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, beijing)
		for day.Weekday() == time.Saturday || day.Weekday() == time.Sunday {
			day = day.AddDate(0, 0, 1)
		}
		return day.Unix(), nil
	default:
		return 0, fmt.Errorf("提现方式无效")
	}
}

func cents(amount float64) (int64, error) {
	value := amount * 100
	if math.IsNaN(value) || math.IsInf(value, 0) || math.Abs(value) > maxExactCents ||
		math.Abs(value-math.Round(value)) > 0.000001 {
		return 0, fmt.Errorf("资金金额或精度异常，请先核对账务")
	}
	return int64(math.Round(value)), nil
}

func account(customer *system.Customer, currency string) (*float64, *float64, string, string, error) {
	switch currency {
	case "CNY":
		return &customer.Balance, &customer.FrozenBalance, "balance", "frozen_balance", nil
	case "HKD":
		return &customer.HKDBalance, &customer.HKDFrozenBalance, "hkd_balance", "hkd_frozen_balance", nil
	default:
		return nil, nil, "", "", fmt.Errorf("资金币种必须是CNY或HKD")
	}
}

// 调用方持有客户行锁，余额变更与业务记录必须在同一事务内。
func move(tx *gorm.DB, customer *system.Customer, currency string, balanceDelta, frozenDelta int64) error {
	balance, frozen, balanceColumn, frozenColumn, err := account(customer, currency)
	if err != nil {
		return err
	}
	balanceCents, err := cents(*balance)
	if err != nil {
		return err
	}
	frozenCents, err := cents(*frozen)
	if err != nil {
		return err
	}
	if frozenCents < 0 || balanceCents+balanceDelta < -maxExactCents || frozenCents+frozenDelta < 0 ||
		balanceCents+balanceDelta > maxExactCents || frozenCents+frozenDelta > maxExactCents {
		return fmt.Errorf("可用余额或冻结金额不足、异常，请先核对账务")
	}
	*balance = float64(balanceCents+balanceDelta) / 100
	*frozen = float64(frozenCents+frozenDelta) / 100
	return tx.Model(customer).Updates(map[string]any{balanceColumn: *balance, frozenColumn: *frozen}).Error
}

func FreezeWithdrawal(tx *gorm.DB, customer *system.Customer, currency string, amount float64) error {
	value, err := cents(amount)
	if err != nil {
		return err
	}
	if value <= 0 {
		return fmt.Errorf("提现金额必须大于零")
	}
	balance, _, _, _, err := account(customer, currency)
	if err != nil {
		return err
	}
	available, err := cents(*balance)
	if err != nil {
		return err
	}
	if available < value {
		return fmt.Errorf("可用余额不足")
	}
	return move(tx, customer, currency, -value, value)
}

func ReviewWithdrawal(tx *gorm.DB, customer *system.Customer, currency string, amount float64, rejected bool) error {
	value, err := cents(amount)
	if err != nil {
		return err
	}
	if value <= 0 {
		return fmt.Errorf("提现冻结金额异常")
	}
	balanceDelta := int64(0)
	if rejected {
		balanceDelta = value
	}
	return move(tx, customer, currency, balanceDelta, -value)
}

func SettleSale(tx *gorm.DB, customer *system.Customer, currency, symbol string, amount float64, now time.Time) error {
	value, err := cents(amount)
	if err != nil {
		return err
	}
	if value < 0 {
		balance, _, column, _, err := account(customer, currency)
		if err != nil {
			return err
		}
		before, err := cents(*balance)
		if err != nil {
			return err
		}
		if before+value < -maxExactCents || before+value > maxExactCents {
			return fmt.Errorf("卖出结算后余额超出精确计算范围")
		}
		*balance = float64(before+value) / 100
		return tx.Model(customer).Update(column, *balance).Error
	}
	if value <= 0 {
		return move(tx, customer, currency, value, 0)
	}
	mode, err := loadReleaseMode(tx, false)
	if err != nil {
		return err
	}
	if mode == Anytime {
		return move(tx, customer, currency, value, 0)
	}
	releaseAt, err := ReleaseAtFor(mode, now, currency)
	if err != nil {
		return err
	}
	if err := move(tx, customer, currency, 0, value); err != nil {
		return err
	}
	return tx.Create(&system.CustomerSaleFreeze{
		CustomerID: customer.ID, Currency: currency, Symbol: symbol,
		Amount: float64(value) / 100, SoldAt: now.Unix(), ReleaseAt: releaseAt,
	}).Error
}

func ReleaseDue(tx *gorm.DB, customer *system.Customer, now time.Time) error {
	var rows []system.CustomerSaleFreeze
	if err := tx.Unscoped().Where("customer_id = ? AND released_at = 0", customer.ID).
		Order("id").Find(&rows).Error; err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	mode, err := loadReleaseMode(tx, true)
	if err != nil {
		return err
	}
	for _, row := range rows {
		value, err := cents(row.Amount)
		if err != nil {
			return err
		}
		if value <= 0 || row.ReleaseAt <= 0 {
			return fmt.Errorf("卖出待交收冻结记录异常")
		}
		soldAt := row.SoldAt
		if soldAt == 0 {
			soldAt = row.CreatedAt.Unix()
			if row.CreatedAt.IsZero() || soldAt >= row.ReleaseAt {
				soldAt = time.Unix(row.ReleaseAt, 0).In(beijing).AddDate(0, 0, -1).Unix()
			}
		}
		if soldAt <= 0 {
			return fmt.Errorf("卖出待交收成交时间异常")
		}
		releaseAt, err := ReleaseAtFor(mode, time.Unix(soldAt, 0), row.Currency)
		if err != nil {
			return err
		}
		if releaseAt != row.ReleaseAt || row.SoldAt == 0 {
			if err := tx.Unscoped().Model(&row).Updates(map[string]any{"release_at": releaseAt, "sold_at": soldAt}).Error; err != nil {
				return err
			}
		}
		if releaseAt > now.Unix() {
			continue
		}
		if err := move(tx, customer, row.Currency, value, -value); err != nil {
			return err
		}
		if err := tx.Unscoped().Model(&row).Update("released_at", now.Unix()).Error; err != nil {
			return err
		}
	}
	return nil
}

func ReleaseAllDue(db *gorm.DB, now time.Time) error {
	var customerIDs []uint
	if err := db.Unscoped().Model(&system.CustomerSaleFreeze{}).
		Joins("JOIN customers ON customers.id = customer_sale_freezes.customer_id AND customers.deleted_at IS NULL").
		Where("released_at = 0").
		Distinct("customer_id").Pluck("customer_id", &customerIDs).Error; err != nil {
		return err
	}
	var failures error
	for _, id := range customerIDs {
		err := db.Transaction(func(tx *gorm.DB) error {
			var customer system.Customer
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&customer, id).Error; err != nil {
				return err
			}
			return ReleaseDue(tx, &customer, now)
		})
		if err != nil {
			failures = errors.Join(failures, fmt.Errorf("客户%d卖出资金解冻失败: %w", id, err))
		}
	}
	return failures
}
