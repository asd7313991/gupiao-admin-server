package customer

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"api-server/db/pgdb/system"
)

func TestCustomerListBindsPartialSearchFilters(t *testing.T) {
	for _, tc := range []struct {
		name, query string
		filters     []string
		values      []any
	}{
		{"部分手机号", "phone=13800", []string{"phone LIKE"}, []any{"%13800%"}},
		{"部分身份证", "idCard=1990", []string{"id_card LIKE"}, []any{"%1990%"}},
		{"部分姓名", "name=Test", []string{"name LIKE"}, []any{"%Test%"}},
		{"组合筛选", "phone=138&idCard=1990&name=Test&group=test&status=2",
			[]string{"phone LIKE", "id_card LIKE", "name LIKE", "group_name =", "status ="},
			[]any{"%138%", "%1990%", "%Test%", "test", uint(2)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := gorm.Open(postgres.Open("host=127.0.0.1 user=test dbname=test sslmode=disable"), &gorm.Config{
				DryRun: true, DisableAutomaticPing: true, SkipDefaultTransaction: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			sqlDB, err := db.DB()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sqlDB.Close() })
			queries := 0
			if err := db.Callback().Query().After("gorm:query").Register("test:search-filters", func(tx *gorm.DB) {
				queries++
				sql := tx.Statement.SQL.String()
				for _, filter := range tc.filters {
					if !strings.Contains(sql, filter) {
						t.Fatalf("统计和记录查询都必须包含筛选%s：%s", filter, sql)
					}
				}
				if len(tx.Statement.Vars) < len(tc.values) || !reflect.DeepEqual(tx.Statement.Vars[:len(tc.values)], tc.values) {
					t.Fatalf("查询参数未按部分匹配绑定：%v", tx.Statement.Vars)
				}
				switch dest := tx.Statement.Dest.(type) {
				case *int64:
					*dest = 1
				case *[]system.Customer:
					*dest = []system.Customer{{Model: gorm.Model{ID: 7}}}
				}
			}); err != nil {
				t.Fatal(err)
			}
			recorder := httptest.NewRecorder()
			context, _ := gin.CreateTestContext(recorder)
			context.Request = httptest.NewRequest(http.MethodGet, "/?page=1&pageSize=20&"+tc.query, nil)
			list(context, func() *gorm.DB { return db })
			if queries != 2 || !strings.Contains(recorder.Body.String(), `"code":200`) {
				t.Fatalf("查询应成功执行统计与记录读取：%d %s", queries, recorder.Body.String())
			}
		})
	}
}
