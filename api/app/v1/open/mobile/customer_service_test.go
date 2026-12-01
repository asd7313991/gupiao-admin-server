package mobile

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func newCustomerServiceContext(method string) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(method, "/kf.html", nil)
	return ctx, recorder
}

func TestCustomerServiceHTMLResponse(t *testing.T) {
	const content = "<html>kf</html>"

	ctx, get := newCustomerServiceContext(http.MethodGet)
	writeCustomerServiceHTML(ctx, content)
	if get.Code != http.StatusOK {
		t.Fatalf("GET status = %d, want 200", get.Code)
	}
	if body := get.Body.String(); body != content {
		t.Fatalf("GET body = %q, want uploaded HTML", body)
	}
	if ct := get.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("GET Content-Type = %q", ct)
	}
	if xfo := get.Header().Get("X-Frame-Options"); xfo != "DENY" {
		t.Fatalf("X-Frame-Options = %q, want DENY", xfo)
	}

	ctx, head := newCustomerServiceContext(http.MethodHead)
	writeCustomerServiceHTML(ctx, content)
	if head.Code != http.StatusOK {
		t.Fatalf("HEAD status = %d, want 200", head.Code)
	}
	if head.Body.Len() != 0 {
		t.Fatalf("HEAD body length = %d, want 0", head.Body.Len())
	}
}

func TestCustomerServiceRedirectFallback(t *testing.T) {
	ctx, redirect := newCustomerServiceContext(http.MethodGet)
	writeCustomerServiceRedirect(ctx, "https://example.com/chat")
	if redirect.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302", redirect.Code)
	}
	if loc := redirect.Header().Get("Location"); loc != "https://example.com/chat" {
		t.Fatalf("Location = %q", loc)
	}

	ctx, empty := newCustomerServiceContext(http.MethodGet)
	writeCustomerServiceRedirect(ctx, "")
	if empty.Code != http.StatusNotFound {
		t.Fatalf("unconfigured status = %d, want 404", empty.Code)
	}
}
