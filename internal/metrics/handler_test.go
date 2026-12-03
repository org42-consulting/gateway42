package metrics

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// scrapeWith serves r through the /metrics handler configured with token and
// no admin session, so only the bearer path can let it in.
func scrapeWith(t *testing.T, token string, r *http.Request) int {
	t.Helper()
	rr := httptest.NewRecorder()
	Handler(token, func(*http.Request) bool { return false }).ServeHTTP(rr, r)
	return rr.Code
}

func TestMetricsAcceptsConfiguredBearerToken(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	r.Header.Set("Authorization", "Bearer scrape-secret")
	if code := scrapeWith(t, "scrape-secret", r); code != http.StatusOK {
		t.Fatalf("status = %d, want 200 for the configured scrape token", code)
	}
}

func TestMetricsRejectsWrongBearerToken(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	r.Header.Set("Authorization", "Bearer nope")
	if code := scrapeWith(t, "scrape-secret", r); code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 for a wrong token", code)
	}
}

// With no token configured the bearer path must be closed, not open to an
// empty "Bearer " header.
func TestMetricsBearerDisabledWhenUnset(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	r.Header.Set("Authorization", "Bearer ")
	if code := scrapeWith(t, "", r); code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 when GW42_METRICS_TOKEN is unset", code)
	}
}
