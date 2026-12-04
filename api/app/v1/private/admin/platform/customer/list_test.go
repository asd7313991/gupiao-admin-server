package customer

import (
	"encoding/json"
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

func TestCustomerBusinessListsIncludeIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, table string
		list        func(*gin.Context, *gorm.DB)
	}{
		{"资金流水", "customer_fund_records", fundRecords},
		{"设备", "customer_devices", devices},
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
			if err := db.Callback().Query().After("gorm:query").Register("test:identity", func(tx *gorm.DB) {
				queries++
				sql := tx.Statement.SQL.String()
				for _, part := range []string{
					tc.table + ".*", "LEFT JOIN customers", "customers.deleted_at IS NULL",
					"AS customer_name", "AS customer_phone", "customers.phone LIKE",
					tc.table + ".id DESC", `"` + tc.table + `"."deleted_at" IS NULL`,
				} {
					if !strings.Contains(sql, part) {
						t.Fatalf("列表必须一次查询客户信息并保留记录筛选：缺少%s，%s", part, sql)
					}
				}
				if !reflect.DeepEqual(tx.Statement.Vars, []any{"%138%"}) {
					t.Fatalf("手机号筛选参数错误：%v", tx.Statement.Vars)
				}
				switch dest := tx.Statement.Dest.(type) {
				case *[]fundRecordResponse:
					*dest = []fundRecordResponse{{
						Model: gorm.Model{ID: 901}, CustomerID: 42,
						CustomerName: "测试客户", CustomerPhone: "138",
					}}
				case *[]deviceResponse:
					*dest = []deviceResponse{{
						Model: gorm.Model{ID: 901}, CustomerID: 42,
						CustomerName: "测试客户", CustomerPhone: "138",
					}}
				}
			}); err != nil {
				t.Fatal(err)
			}
			recorder := httptest.NewRecorder()
			context, _ := gin.CreateTestContext(recorder)
			context.Request = httptest.NewRequest(http.MethodGet, "/?phone=138", nil)
			tc.list(context, db)
			var body struct {
				Code int `json:"code"`
				Data []struct {
					ID            uint   `json:"id"`
					CustomerID    uint   `json:"customer_id"`
					CustomerName  string `json:"customer_name"`
					CustomerPhone string `json:"customer_phone"`
				} `json:"data"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if queries != 1 || body.Code != 200 || len(body.Data) != 1 {
				t.Fatalf("列表应单次查询返回数据：%d %s", queries, recorder.Body.String())
			}
			record := body.Data[0]
			if record.ID != 901 || record.CustomerID != 42 || record.CustomerName != "测试客户" || record.CustomerPhone != "138" {
				t.Fatalf("记录ID和客户身份必须独立保留：%+v", record)
			}
		})
	}
}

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
