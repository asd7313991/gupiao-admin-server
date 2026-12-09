package customer

import (
	"errors"
	"math"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"api-server/api/middleware"
	"api-server/api/response"
	"api-server/db/pgdb"
	"api-server/db/pgdb/system"
)

type deletedCustomerResponse struct {
	ID               uint    `json:"id"`
	Name             string  `json:"name"`
	Phone            string  `json:"phone"`
	GroupName        string  `json:"group_name"`
	Balance          float64 `json:"balance"`
	HKDBalance       float64 `json:"hkd_balance"`
	FrozenBalance    float64 `json:"frozen_balance"`
	HKDFrozenBalance float64 `json:"hkd_frozen_balance"`
	StrategyBalance  float64 `json:"strategy_balance"`
	DeletedAt        int64   `json:"deleted_at"`
}

func ListDeleted(c *gin.Context) {
	listDeleted(c, pgdb.GetClient())
}

func listDeleted(c *gin.Context, client *gorm.DB) {
	c.Header("Cache-Control", "no-store")
	var query struct {
		Phone string `form:"phone"`
		Name  string `form:"name"`
	}
	if !middleware.CheckParam(&query, c) {
		return
	}
	page, size := middleware.GetPage(c), middleware.GetPageSize(c)
	if page < 1 || size < 1 || size > 100 {
		response.ReturnError(c, response.INVALID_ARGUMENT, "页码须大于零，每页数量须为1至100")
		return
	}
	db := client.Unscoped().Model(&system.Customer{}).Where("deleted_at IS NOT NULL")
	if phone := strings.TrimSpace(query.Phone); phone != "" {
		db = db.Where("phone LIKE ?", "%"+phone+"%")
	}
	if name := strings.TrimSpace(query.Name); name != "" {
		db = db.Where("name LIKE ?", "%"+name+"%")
	}
	var total int64
	if err := db.Count(&total).Error; err != nil {
		response.ReturnError(c, response.DATA_LOSS, "查询已删除账号失败")
		return
	}
	var customers []system.Customer
	if err := db.Select("id", "name", "phone", "group_name", "balance", "hkd_balance",
		"frozen_balance", "hkd_frozen_balance", "strategy_balance", "deleted_at").
		Order("deleted_at DESC, id DESC").
		Offset((page - 1) * size).
		Limit(size).Find(&customers).Error; err != nil {
		response.ReturnError(c, response.DATA_LOSS, "查询已删除账号失败")
		return
	}
	records := make([]deletedCustomerResponse, len(customers))
	for index, customer := range customers {
		records[index] = deletedCustomerResponse{
			ID: customer.ID, Name: customer.Name, Phone: customer.Phone, GroupName: customer.GroupName,
			Balance: customer.Balance, HKDBalance: customer.HKDBalance, FrozenBalance: customer.FrozenBalance,
			HKDFrozenBalance: customer.HKDFrozenBalance, StrategyBalance: customer.StrategyBalance,
			DeletedAt: customer.DeletedAt.Time.Unix(),
		}
	}
	response.ReturnData(c, gin.H{"records": records, "total": total})
}

func Restore(c *gin.Context) {
	changeAccountState(c, "restore")
}

func Purge(c *gin.Context) {
	changeAccountState(c, "purge")
}

func changeAccountState(c *gin.Context, action string) {
	operatorID := middleware.GetCurrentUserID(c)
	if operatorID == 0 {
		response.ReturnError(c, response.UNAUTHENTICATED, "请先登录后台管理员账号")
		return
	}
	var input struct {
		ID           uint   `json:"id" binding:"required"`
		ConfirmPhone string `json:"confirm_phone"`
	}
	if !middleware.CheckParam(&input, c) {
		return
	}
	var rejection string
	err := pgdb.GetClient().Transaction(func(tx *gorm.DB) error {
		var customer system.Customer
		if err := tx.Unscoped().Clauses(clause.Locking{Strength: "UPDATE"}).First(&customer, input.ID).Error; err != nil {
			return err
		}
		if action == "delete" && customer.DeletedAt.Valid {
			rejection = "该账号已删除，请在已删除账号列表中处理"
			return errors.New(rejection)
		}
		if action != "delete" && !customer.DeletedAt.Valid {
			rejection = "只能恢复或彻底删除已删除的账号"
			return errors.New(rejection)
		}
		if action == "purge" {
			if strings.TrimSpace(input.ConfirmPhone) != customer.Phone {
				rejection = "确认手机号不匹配，未执行彻底删除"
				return errors.New(rejection)
			}
			blocker, err := purgeAccountBlocker(tx, customer)
			if err != nil {
				return err
			}
			if blocker != "" {
				rejection = blocker
				return errors.New(rejection)
			}
			if err := tx.Unscoped().Delete(&customer).Error; err != nil {
				return err
			}
		} else {
			var deletedAt any
			if action == "delete" {
				deletedAt = time.Now()
			}
			if err := tx.Unscoped().Model(&customer).Updates(map[string]any{
				"deleted_at": deletedAt, "session_version": gorm.Expr("session_version + 1"),
			}).Error; err != nil {
				return err
			}
		}
		return tx.Create(&system.CustomerAccountAction{
			CustomerID: customer.ID, OperatorID: operatorID,
			OperatorAccount: middleware.GetCurrentAccount(c), Action: action,
		}).Error
	})
	if rejection != "" {
		response.ReturnError(c, response.FAILED_PRECONDITION, rejection)
		return
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		response.ReturnError(c, response.NOT_FOUND, "账号不存在或已彻底删除")
		return
	}
	if err != nil {
		zap.L().Error("账号状态操作失败", zap.Uint("customer_id", input.ID), zap.String("action", action), zap.Error(err))
		response.ReturnError(c, response.DATA_LOSS, "账号操作失败，请刷新列表核对后重试")
		return
	}
	response.ReturnData(c, nil)
}

func purgeAccountBlocker(tx *gorm.DB, customer system.Customer) (string, error) {
	for _, amount := range []float64{customer.Balance, customer.HKDBalance, customer.FrozenBalance, customer.HKDFrozenBalance, customer.StrategyBalance} {
		if amount != 0 || math.IsNaN(amount) || math.IsInf(amount, 0) {
			return "账号仍有余额、冻结资金、策略金或欠款，请先恢复账号并核账结清", nil
		}
	}
	for _, check := range []struct {
		model     any
		condition string
		message   string
	}{
		{&system.TradePosition{}, "position_qty <> 0 OR margin <> 0 OR available_qty <> 0 OR unsettled_qty <> 0", "账号仍有持仓或持仓担保金，请先恢复并处理"},
		{&system.LimitOrder{}, "COALESCE(status, '') NOT IN ('filled', 'cancelled') OR frozen_amount <> 0 OR frozen_quantity <> 0", "账号仍有待处理委托或冻结委托资金，请先恢复并处理"},
		{&system.FinanceRecharge{}, "COALESCE(status, 0) NOT IN (1, 3)", "账号仍有待处理充值，请先恢复并处理"},
		{&system.FinanceWithdrawal{}, "COALESCE(status, 0) NOT IN (1, 3)", "账号仍有待处理提现，请先恢复并处理"},
	} {
		var count int64
		if err := tx.Unscoped().Model(check.model).Where("customer_id = ?", customer.ID).
			Where("(" + check.condition + ")").Count(&count).Error; err != nil {
			return "", err
		}
		if count > 0 {
			return check.message, nil
		}
	}
	return "", nil
}
