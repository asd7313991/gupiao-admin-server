package mobile

import (
	"net/http"

	"api-server/api/response"
	"api-server/db/pgdb"
	"api-server/db/pgdb/system"
	"api-server/util/customerservice"
	"github.com/gin-gonic/gin"
)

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
	writeCustomerServicePage(c, file)
}

func writeCustomerServicePage(c *gin.Context, file customerservice.HTMLFile) {
	if file.Content == "" {
		c.String(http.StatusNotFound, "暂未发布客服页面")
		return
	}
	c.Header("Content-Security-Policy", "sandbox allow-scripts allow-forms allow-downloads; frame-ancestors 'self' https://localhost capacitor://localhost; object-src 'none'; base-uri 'none'")
	c.Writer.Header().Del("X-Frame-Options")
	if c.Request.Method == http.MethodHead {
		c.Header("Content-Type", "text/html; charset=utf-8")
		c.Status(http.StatusOK)
		return
	}
	const ready = `<script>if (window.parent !== window) window.parent.postMessage('customer-service-ready', '*')</script>`
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(file.Content+"\n"+ready))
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
