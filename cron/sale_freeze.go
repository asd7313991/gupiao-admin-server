package cron

import (
	"time"

	"api-server/db/pgdb"
	"api-server/util/fundfreeze"
	"github.com/go-co-op/gocron/v2"
	"go.uber.org/zap"
)

func InitSaleFreezeJob() {
	if _, err := scheduler.NewJob(gocron.CronJob("* * * * *", false), gocron.NewTask(runSaleFreeze)); err != nil {
		zap.L().Error("创建卖出资金解冻任务失败", zap.Error(err))
		return
	}
	runSaleFreeze()
}

func runSaleFreeze() {
	if err := fundfreeze.ReleaseAllDue(pgdb.GetClient(), time.Now()); err != nil {
		zap.L().Error("卖出资金解冻失败", zap.Error(err))
	}
}
