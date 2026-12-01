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
	for _, tc := range []struct {
		method  string
		content string
		status  int
	}{
		{http.MethodGet, "", http.StatusNotFound},
		{http.MethodGet, content, http.StatusOK},
		{http.MethodHead, content, http.StatusOK},
	} {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(tc.method, "/kf.html", nil)
		c.Header("X-Frame-Options", "DENY")
		writeCustomerServicePage(c, customerservice.HTMLFile{Content: tc.content})
		if recorder.Code != tc.status {
			t.Fatalf("%s: got status %d, want %d", tc.method, recorder.Code, tc.status)
		}
		if tc.status != http.StatusOK {
			continue
		}
		if csp := recorder.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox allow-scripts") || strings.Contains(csp, "allow-same-origin") {
			t.Fatalf("unsafe sandbox policy: %s", csp)
		}
		if recorder.Header().Get("X-Frame-Options") != "" {
			t.Fatal("global frame denial must not override customer service embedding")
		}
		if tc.method == http.MethodHead && recorder.Body.Len() != 0 {
			t.Fatal("HEAD must not return HTML")
		}
		if tc.method == http.MethodGet && (!strings.HasPrefix(recorder.Body.String(), content) || !strings.Contains(recorder.Body.String(), "customer-service-ready")) {
			t.Fatal("published page must include the upload and embedded ready message")
		}
	}
}
