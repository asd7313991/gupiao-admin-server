package mobile

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"api-server/util/customerservice"

	"github.com/gin-gonic/gin"
)

func TestPublishedCustomerServicePage(t *testing.T) {
	const content = "<!doctype html><title>客服</title>"
	const customerServiceHost = "chat.example.net"
	const customerServiceURL = "https://" + customerServiceHost + "/kf.html"
	t.Setenv(customerServiceHostEnv, " CHAT.EXAMPLE.NET ")
	for _, tc := range []struct {
		method  string
		host    string
		content string
		status  int
	}{
		{http.MethodGet, customerServiceHost, "", http.StatusNotFound},
		{http.MethodGet, "mobile.example.test", "", http.StatusNotFound},
		{http.MethodGet, "mobile.example.test", content, http.StatusFound},
		{http.MethodGet, "admin.example.test", content, http.StatusFound},
		{http.MethodHead, "mobile.example.test", content, http.StatusFound},
		{http.MethodGet, customerServiceHost, content, http.StatusOK},
		{http.MethodHead, customerServiceHost, content, http.StatusOK},
	} {
		recorder := httptest.NewRecorder()
		router := gin.New()
		router.Handle(tc.method, "/kf.html", func(c *gin.Context) {
			writeCustomerServicePage(c, customerservice.HTMLFile{Content: tc.content})
		})
		request := httptest.NewRequest(tc.method, "/kf.html", nil)
		request.Host = tc.host
		request.Header.Set("X-Forwarded-Host", customerServiceHost)
		router.ServeHTTP(recorder, request)
		if recorder.Code != tc.status {
			t.Fatalf("%s: got status %d, want %d", tc.method, recorder.Code, tc.status)
		}

		if tc.status == http.StatusFound {
			if recorder.Header().Get("Location") != customerServiceURL || strings.Contains(recorder.Body.String(), content) {
				t.Fatal("only the dedicated public host may serve the uploaded HTML")
			}
			continue
		}
		if tc.status != http.StatusOK {
			continue
		}
		if csp := recorder.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") || strings.Contains(csp, "sandbox") {
			t.Fatalf("expected top-level page with cookie access: %s", csp)
		}
		if recorder.Header().Get("X-Frame-Options") != "DENY" {
			t.Fatal("the customer service page must not be embedded")
		}
		if tc.method == http.MethodHead && recorder.Body.Len() != 0 {
			t.Fatal("HEAD must not return HTML")
		}
		if tc.method == http.MethodGet && recorder.Body.String() != content {
			t.Fatal("published page must contain the untouched upload")
		}
	}
}

func TestPublishedCustomerServiceRequiresDedicatedHost(t *testing.T) {
	for _, host := range []string{"", "https://chat.example.net", "chat.example.net/path", "localhost"} {
		t.Run(host, func(t *testing.T) {
			t.Setenv(customerServiceHostEnv, host)
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodGet, "https://mobile.example.test/kf.html", nil)
			writeCustomerServicePage(c, customerservice.HTMLFile{Content: "<html></html>"})
			if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Location") != "" {
				t.Fatal("invalid configuration must not serve or redirect to uploaded HTML")
			}
		})
	}
}
