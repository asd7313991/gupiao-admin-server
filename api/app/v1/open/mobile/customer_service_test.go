package mobile

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestCustomerServiceRedirect(t *testing.T) {
	const link = "https://chat.example.net/visitor?site=1#chat"
	for _, tc := range []struct {
		name     string
		method   string
		link     string
		status   int
		location string
	}{
		{"configured GET redirects to visitor link", http.MethodGet, link, http.StatusFound, link},
		{"configured HEAD redirects to visitor link", http.MethodHead, link, http.StatusFound, link},
		{"unconfigured link returns not found", http.MethodGet, "", http.StatusNotFound, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			router := gin.New()
			router.Handle(tc.method, "/kf.html", func(c *gin.Context) {
				writeCustomerServiceRedirect(c, tc.link)
			})
			router.ServeHTTP(recorder, httptest.NewRequest(tc.method, "/kf.html", nil))
			if recorder.Code != tc.status {
				t.Fatalf("got status %d, want %d", recorder.Code, tc.status)
			}
			if got := recorder.Header().Get("Location"); got != tc.location {
				t.Fatalf("got Location %q, want %q", got, tc.location)
			}
		})
	}
}
