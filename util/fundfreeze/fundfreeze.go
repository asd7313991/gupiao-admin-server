package fundfreeze

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"api-server/db/pgdb/system"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const maxExactCents = 9007199254740991

var beijing = time.FixedZone("Asia/Shanghai", 8*60*60)

func NextReleaseAt(now time.Time) int64 {
	local := now.In(beijing)
	return time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, beijing).Unix()
}

func SaleEnabled(tx *gorm.DB) (bool, error) {
	var row system.AppSystemSetting
	if err := tx.First(&row).Error; err != nil {
		return false, err
	}
	var config struct {
		Recharge struct {
			SameDaySellWithdraw bool `json:"sameDaySellWithdraw"`
		} `json:"recharge"`
	}
	if err := json.Unmarshal([]byte(row.Config), &config); err != nil {
		return false, err
	}
	return config.Recharge.SameDaySellWithdraw, nil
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

func SettleSale(tx *gorm.DB, customer *system.Customer, currency, symbol string, amount float64, now time.Time, freeze bool) error {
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
	if !freeze || value <= 0 {
		return move(tx, customer, currency, value, 0)
	}
	if err := move(tx, customer, currency, 0, value); err != nil {
		return err
	}
	return tx.Create(&system.CustomerSaleFreeze{
		CustomerID: customer.ID, Currency: currency, Symbol: symbol,
		Amount: float64(value) / 100, ReleaseAt: NextReleaseAt(now),
	}).Error
}

func ReleaseDue(tx *gorm.DB, customer *system.Customer, now time.Time) error {
	var rows []system.CustomerSaleFreeze
	if err := tx.Unscoped().Where("customer_id = ? AND released_at = 0 AND release_at <= ?", customer.ID, now.Unix()).
		Order("id").Find(&rows).Error; err != nil {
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
		Where("released_at = 0 AND release_at <= ?", now.Unix()).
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
