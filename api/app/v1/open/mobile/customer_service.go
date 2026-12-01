package mobile

import (
	"net/http"

	"api-server/api/response"
	"api-server/db/pgdb"
	"api-server/db/pgdb/system"
	"api-server/util/customerservice"
	"github.com/gin-gonic/gin"
)

// CustomerServicePage 与 shenhua_gold 一致：/kf.html 直接打开后台“客服设置”上传的米多客 HTML。
func CustomerServicePage(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("X-Content-Type-Options", "nosniff")
	var setting system.AppSystemSetting
	if err := pgdb.GetClient().First(&setting).Error; err != nil {
		c.String(http.StatusServiceUnavailable, "客服暂时无法访问，请稍后重试")
		return
	}
	file, err := customerservice.HTMLFromConfig(setting.Config)
	if err != nil {
		c.String(http.StatusInternalServerError, "客服文件配置异常")
		return
	}
	if file.Content != "" {
		writeCustomerServiceHTML(c, file.Content)
		return
	}
	link, err := customerservice.FromConfig(setting.Config)
	if err != nil {
		c.String(http.StatusInternalServerError, "客服链接配置异常，请联系平台管理员")
		return
	}
	writeCustomerServiceRedirect(c, link)
}

func writeCustomerServiceHTML(c *gin.Context, content string) {
	c.Header("Content-Security-Policy", "frame-ancestors 'none'; object-src 'none'; base-uri 'none'")
	c.Header("X-Frame-Options", "DENY")
	c.Header("Cross-Origin-Opener-Policy", "same-origin")
	if c.Request.Method == http.MethodHead {
		c.Header("Content-Type", "text/html; charset=utf-8")
		c.Status(http.StatusOK)
		return
	}
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(content))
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
