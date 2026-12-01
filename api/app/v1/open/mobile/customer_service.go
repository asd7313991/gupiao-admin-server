package mobile

import (
	"net/http"

	"api-server/api/response"
	"api-server/db/pgdb"
	"api-server/db/pgdb/system"
	"api-server/util/customerservice"
	"github.com/gin-gonic/gin"
)

// CustomerServicePage 与 shenhua_gold 一致：/kf.html 302 跳转到后台“客服设置”保存的米多客访客链接。
func CustomerServicePage(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("X-Content-Type-Options", "nosniff")
	var setting system.AppSystemSetting
	if err := pgdb.GetClient().First(&setting).Error; err != nil {
		c.String(http.StatusServiceUnavailable, "客服暂时无法访问，请稍后重试")
		return
	}
	link, err := customerservice.FromConfig(setting.Config)
	if err != nil {
		c.String(http.StatusInternalServerError, "客服链接配置异常，请联系平台管理员")
		return
	}
	writeCustomerServiceRedirect(c, link)
}

func writeCustomerServiceRedirect(c *gin.Context, link string) {
	if link == "" {
		c.String(http.StatusNotFound, "在线客服暂未配置")
		return
	}
	c.Redirect(http.StatusFound, link)
}

func CustomerService(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var setting system.AppSystemSetting
	if err := pgdb.GetClient().First(&setting).Error; err != nil {
		response.ReturnError(c, response.DATA_LOSS, "客服配置读取失败，请稍后重试")
		return
	}
	link, err := customerservice.FromConfig(setting.Config)
	if err != nil {
		response.ReturnError(c, response.DATA_LOSS, "客服链接配置异常，请联系平台管理员")
		return
	}
	response.ReturnData(c, gin.H{"url": link})
}
