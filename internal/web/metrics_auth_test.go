package web

import (
	"gateway42/internal/metrics"
	"net/http"
	"net/http/httptest"
	"testing"
)

func withMetricsToken(t *testing.T, token string) {
	t.Helper()
	prev := cfg.MetricsToken
	cfg.MetricsToken = token
	t.Cleanup(func() { cfg.MetricsToken = prev })
}

func scrape(t *testing.T, r *http.Request) int {
	t.Helper()
	rr := httptest.NewRecorder()
	metrics.Handler(cfg.MetricsToken, testServer().IsAdmin).ServeHTTP(rr, r)
	return rr.Code
}

func TestMetricsStillAcceptsAdminSession(t *testing.T) {
	withSessionStore(t)
	withMetricsToken(t, "scrape-secret")

	r := requestWithSession(t, http.MethodGet, "/metrics", map[interface{}]interface{}{"admin": true})
	if code := scrape(t, r); code != http.StatusOK {
		t.Fatalf("status = %d, want 200 for an admin session", code)
	}
}
