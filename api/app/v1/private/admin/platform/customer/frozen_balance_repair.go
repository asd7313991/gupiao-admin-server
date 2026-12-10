package customer

import (
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"api-server/api/middleware"
	"api-server/api/response"
	"api-server/db/pgdb"
	"api-server/db/pgdb/system"
)

func RepairFrozenBalance(c *gin.Context) {
	operatorID := middleware.GetCurrentUserID(c)
	if operatorID == 0 {
		response.ReturnError(c, response.UNAUTHENTICATED, "请先登录后台管理员账号")
		return
	}
	var input struct {
		ID        uint   `json:"id" binding:"required"`
		RequestID string `json:"request_id" binding:"required"`
		Currency  string `json:"currency" binding:"required"`
		Reason    string `json:"reason" binding:"required"`
	}
	if !middleware.CheckParam(&input, c) {
		return
	}
	input.RequestID = strings.TrimSpace(input.RequestID)
	input.Reason = strings.TrimSpace(input.Reason)
	if input.Currency != "CNY" && input.Currency != "HKD" {
		response.ReturnError(c, response.INVALID_ARGUMENT, "修复币种必须是CNY或HKD")
		return
	}
	if input.RequestID == "" || len(input.RequestID) > 64 || input.Reason == "" || utf8.RuneCountInString(input.Reason) > 500 {
		response.ReturnError(c, response.INVALID_ARGUMENT, "请求编号无效或修复原因未填写、超过500字")
		return
	}
	var audit system.CustomerFrozenBalanceRepair
	var rejection string
	err := pgdb.GetClient().Transaction(func(tx *gorm.DB) error {
		var customer system.Customer
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&customer, input.ID).Error; err != nil {
			return err
		}
		if err := tx.Where("request_id = ?", input.RequestID).Limit(1).Find(&audit).Error; err != nil {
			return err
		}
		if audit.ID != 0 {
			if audit.CustomerID != input.ID || audit.OperatorID != operatorID ||
				audit.Currency != input.Currency || audit.Reason != input.Reason {
				rejection = "该请求编号已用于其他冻结金额修复，请重新打开修复窗口"
				return errors.New(rejection)
			}
			return nil
		}
		if customer.FundStatus != system.StatusEnabled {
			rejection = "资金账户已锁定，请先核对并解锁后再修复"
			return errors.New(rejection)
		}
		blocker, err := frozenBalanceRepairBlocker(tx, customer.ID, input.Currency)
		if err != nil {
			return err
		}
		if blocker != "" {
			rejection = blocker
			return errors.New(rejection)
		}
		balance, frozen := customer.Balance, customer.FrozenBalance
		balanceColumn, frozenColumn := "balance", "frozen_balance"
		if input.Currency == "HKD" {
			balance, frozen = customer.HKDBalance, customer.HKDFrozenBalance
			balanceColumn, frozenColumn = "hkd_balance", "hkd_frozen_balance"
		}
		balanceCents, balanceValid := correctionCents(balance)
		frozenCents, frozenValid := correctionCents(frozen)
		if !balanceValid || !frozenValid || frozenCents < 0 {
			rejection = "当前余额或冻结金额的精度、数值异常，请先核对账务"
			return errors.New(rejection)
		}
		if frozenCents == 0 {
			rejection = "该币种没有可释放的冻结金额"
			return errors.New(rejection)
		}
		afterCents := balanceCents + frozenCents
		if afterCents < 0 || afterCents > maxExactCents {
			rejection = "释放后余额不能为负数或超出精确计算范围，请先核对账务"
			return errors.New(rejection)
		}
		audit = system.CustomerFrozenBalanceRepair{
			RequestID: input.RequestID, CustomerID: customer.ID,
			OperatorID: operatorID, OperatorAccount: middleware.GetCurrentAccount(c),
			Currency: input.Currency, Amount: float64(frozenCents) / 100,
			BalanceBefore: float64(balanceCents) / 100, BalanceAfter: float64(afterCents) / 100,
			FrozenBefore: float64(frozenCents) / 100, FrozenAfter: 0, Reason: input.Reason,
		}
		if err := tx.Model(&customer).Updates(map[string]interface{}{
			balanceColumn: audit.BalanceAfter, frozenColumn: 0,
		}).Error; err != nil {
			return err
		}
		return tx.Create(&audit).Error
	})
	if rejection != "" {
		response.ReturnError(c, response.FAILED_PRECONDITION, rejection)
		return
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		response.ReturnError(c, response.NOT_FOUND, "客户不存在")
		return
	}
	if err != nil {
		zap.L().Error("后台冻结金额修复失败", zap.Uint("customer_id", input.ID), zap.String("request_id", input.RequestID), zap.Error(err))
		response.ReturnError(c, response.DATA_LOSS, "冻结金额修复结果未确认，请使用原请求重试或核对后台审计")
		return
	}
	response.ReturnData(c, audit)
}

func frozenBalanceRepairBlocker(tx *gorm.DB, customerID uint, currency string) (string, error) {
	// 软删除的待处理记录也可能仍占用资金，不能因列表不可见就忽略。
	orders := tx.Unscoped().Model(&system.LimitOrder{}).
		Where("customer_id = ? AND status = ?", customerID, "pending")
	if currency == "HKD" {
		orders = orders.Where("UPPER(symbol) LIKE ?", "%.HK")
	} else {
		orders = orders.Where("UPPER(symbol) NOT LIKE ?", "%.HK")
	}
	var orderCount int64
	if err := orders.Count(&orderCount).Error; err != nil {
		return "", err
	}
	if orderCount > 0 {
		return "该币种仍有待成交挂单，请先处理挂单后再修复冻结金额", nil
	}
	var withdrawalCount int64
	if err := tx.Unscoped().Model(&system.FinanceWithdrawal{}).
		Where("customer_id = ? AND status = ?", customerID, system.StatusDisabled).
		Where("currency = ? OR currency IS NULL OR currency NOT IN ?", currency, []string{"CNY", "HKD"}).
		Count(&withdrawalCount).Error; err != nil {
		return "", err
	}
	if withdrawalCount > 0 {
		return "该币种仍有待审核提现或存在币种不明的待审核提现，请先处理后再修复冻结金额", nil
	}
	var settlementCount int64
	if err := tx.Unscoped().Model(&system.CustomerSaleFreeze{}).
		Where("customer_id = ? AND currency = ? AND released_at = 0", customerID, currency).
		Count(&settlementCount).Error; err != nil {
		return "", err
	}
	if settlementCount > 0 {
		return "该币种仍有卖出待交收冻结，请等待系统正常解冻，不能通过修复提前释放", nil
	}
	return "", nil
}
