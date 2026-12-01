package setting

import (
	"net/http"

	"api-server/api/response"
	"api-server/db/pgdb"
	"api-server/db/pgdb/system"
	"api-server/util/customerservice"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func GetCustomerService(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var setting system.AppSystemSetting
	if err := pgdb.GetClient().First(&setting).Error; err != nil {
		response.ReturnError(c, response.DATA_LOSS, "读取客服设置失败")
		return
	}
	link, err := customerservice.FromConfig(setting.Config)
	if err != nil {
		response.ReturnError(c, response.DATA_LOSS, err.Error())
		return
	}
	file, err := customerservice.HTMLFromConfig(setting.Config)
	if err != nil {
		response.ReturnError(c, response.DATA_LOSS, "读取客服 HTML 失败")
		return
	}
	response.ReturnData(c, gin.H{"url": link, "filename": file.Filename})
}

func SaveCustomerService(c *gin.Context) {
	var input struct {
		URL  *string                   `json:"url"`
		HTML *customerservice.HTMLFile `json:"html"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20)
	if err := c.ShouldBindJSON(&input); err != nil {
		response.ReturnError(c, response.INVALID_ARGUMENT, "客服设置格式错误或上传内容过大")
		return
	}
	if input.URL == nil && input.HTML == nil {
		response.ReturnError(c, response.INVALID_ARGUMENT, "请提供客服文件或链接")
		return
	}
	if input.URL != nil {
		link, err := customerservice.ValidateURL(*input.URL)
		if err != nil {
			response.ReturnError(c, response.INVALID_ARGUMENT, err.Error())
			return
		}
		input.URL = &link
	}
	if input.HTML != nil {
		if err := input.HTML.Validate(); err != nil {
			response.ReturnError(c, response.INVALID_ARGUMENT, err.Error())
			return
		}
	}
	var link, filename string
	err := pgdb.GetClient().Transaction(func(tx *gorm.DB) error {
		var setting system.AppSystemSetting
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&setting).Error; err != nil {
			return err
		}
		content := setting.Config
		var err error
		if input.URL != nil {
			content, err = customerservice.WithURL(content, *input.URL)
			if err != nil {
				return err
			}
		}
		if input.HTML != nil {
			content, err = customerservice.WithHTML(content, *input.HTML)
			if err != nil {
				return err
			}
		}
		link, err = customerservice.FromConfig(content)
		if err != nil {
			return err
		}
		file, err := customerservice.HTMLFromConfig(content)
		if err != nil {
			return err
		}
		filename = file.Filename
		return tx.Model(&setting).Update("config", content).Error
	})
	if err != nil {
		response.ReturnError(c, response.DATA_LOSS, "保存客服设置失败")
		return
	}
	response.ReturnData(c, gin.H{"url": link, "filename": filename})
}
