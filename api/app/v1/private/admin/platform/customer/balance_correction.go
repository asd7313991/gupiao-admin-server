package customer

import (
	"errors"
	"math"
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

const maxExactCents = 9007199254740991

func correctionCents(amount float64) (int64, bool) {
	cents := amount * 100
	if math.IsNaN(cents) || math.IsInf(cents, 0) || math.Abs(cents) > maxExactCents ||
		math.Abs(cents-math.Round(cents)) > 0.000001 {
		return 0, false
	}
	return int64(math.Round(cents)), true
}

func CorrectBalance(c *gin.Context) {
	operatorID := middleware.GetCurrentUserID(c)
	if operatorID == 0 {
		response.ReturnError(c, response.UNAUTHENTICATED, "请先登录后台管理员账号")
		return
	}
	var input struct {
		ID        uint    `json:"id" binding:"required"`
		RequestID string  `json:"request_id" binding:"required"`
		Currency  string  `json:"currency" binding:"required"`
		Amount    float64 `json:"amount"`
		Reason    string  `json:"reason" binding:"required"`
	}
	if !middleware.CheckParam(&input, c) {
		return
	}
	input.RequestID = strings.TrimSpace(input.RequestID)
	input.Reason = strings.TrimSpace(input.Reason)
	amountCents, valid := correctionCents(input.Amount)
	if !valid || amountCents == 0 {
		response.ReturnError(c, response.INVALID_ARGUMENT, "修正金额须为非零有效金额，最多两位小数且不能超出精确计算范围")
		return
	}
	if input.Currency != "CNY" && input.Currency != "HKD" {
		response.ReturnError(c, response.INVALID_ARGUMENT, "修正币种必须是CNY或HKD")
		return
	}
	if input.RequestID == "" || len(input.RequestID) > 64 || input.Reason == "" || utf8.RuneCountInString(input.Reason) > 500 {
		response.ReturnError(c, response.INVALID_ARGUMENT, "请求编号无效或修正原因未填写、超过500字")
		return
	}
	var audit system.CustomerBalanceCorrection
	var rejection string
	err := pgdb.GetClient().Transaction(func(tx *gorm.DB) error {
		var customer system.Customer
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&customer, input.ID).Error; err != nil {
			return err
		}
		result := tx.Where("request_id = ?", input.RequestID).Limit(1).Find(&audit)
		if result.Error != nil {
			return result.Error
		}
		if audit.ID != 0 {
			if audit.CustomerID != input.ID || audit.OperatorID != operatorID || audit.Currency != input.Currency ||
				audit.Amount != float64(amountCents)/100 || audit.Reason != input.Reason {
				rejection = "该请求编号已用于其他余额修正，请重新打开修正窗口"
				return errors.New(rejection)
			}
			return nil
		}
		if customer.FundStatus != system.StatusEnabled {
			rejection = "资金账户已锁定，请先核对并解锁后再修正"
			return errors.New(rejection)
		}
		balance, column := customer.Balance, "balance"
		if input.Currency == "HKD" {
			balance, column = customer.HKDBalance, "hkd_balance"
		}
		beforeCents, valid := correctionCents(balance)
		if !valid {
			rejection = "当前余额精度或数值异常，请先核对账务"
			return errors.New(rejection)
		}
		afterCents := beforeCents + amountCents
		if afterCents < 0 {
			rejection = "余额不足，修正后可用余额不能为负数"
			return errors.New(rejection)
		}
		if afterCents > maxExactCents {
			rejection = "修正后余额超出精确计算范围"
			return errors.New(rejection)
		}
		audit = system.CustomerBalanceCorrection{
			RequestID: input.RequestID, CustomerID: customer.ID,
			OperatorID: operatorID, OperatorAccount: middleware.GetCurrentAccount(c),
			Currency: input.Currency, Amount: float64(amountCents) / 100,
			BalanceBefore: float64(beforeCents) / 100, BalanceAfter: float64(afterCents) / 100, Reason: input.Reason,
		}
		if err := tx.Model(&customer).Update(column, audit.BalanceAfter).Error; err != nil {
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
		zap.L().Error("后台余额修正失败", zap.Uint("customer_id", input.ID), zap.String("request_id", input.RequestID), zap.Error(err))
		response.ReturnError(c, response.DATA_LOSS, "余额修正结果未确认，请使用原请求重试或核对后台审计")
		return
	}
	response.ReturnData(c, audit)
}
