package mobile

import (
	"net/http"
	"os"
	"regexp"
	"strings"

	"api-server/api/response"
	"api-server/db/pgdb"
	"api-server/db/pgdb/system"
	"api-server/util/customerservice"
	"github.com/gin-gonic/gin"
)

const customerServiceHostEnv = "CUSTOMER_SERVICE_HTML_HOST"

var customerServiceHostname = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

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
	htmlHost := strings.ToLower(strings.TrimSpace(os.Getenv(customerServiceHostEnv)))
	if len(htmlHost) > 253 || !customerServiceHostname.MatchString(htmlHost) {
		c.String(http.StatusServiceUnavailable, "客服 HTML 托管域名未配置或配置无效")
		return
	}
	if !strings.EqualFold(c.Request.Host, htmlHost) {
		http.Redirect(c.Writer, c.Request, "https://"+htmlHost+"/kf.html", http.StatusFound)
		return
	}
	c.Header("Content-Security-Policy", "frame-ancestors 'none'; object-src 'none'; base-uri 'none'")
	c.Header("X-Frame-Options", "DENY")
	c.Header("Cross-Origin-Opener-Policy", "same-origin")
	if c.Request.Method == http.MethodHead {
		c.Header("Content-Type", "text/html; charset=utf-8")
		c.Status(http.StatusOK)
		return
	}
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(file.Content))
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
