package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A login page left open past SESSION_TIMEOUT (typically right after a forced
// logout, when the operator has walked away) submits a token whose cookie the
// browser has already dropped. That is an expired session, not a forgery: the
// operator belongs back on a fresh login page with a reason, not on a bare 403.
func TestLoginWithExpiredSessionRedirectsToLogin(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	req := httptest.NewRequest(http.MethodPost, "/admin",
		strings.NewReader("_csrf=stale-token&password=whatever"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	rec := serve(setupRouter(), req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status %d, want 303; body %q", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "/" {
		t.Errorf("Location %q, want /", loc)
	}
	if len(rec.Result().Cookies()) == 0 {
		t.Error("no session cookie set: the login page would have no flash to show")
	}
}

// fetch() callers send the token in a header and already treat 401 as
// "go to the login page"; a 303 would be followed silently into login HTML.
func TestHeaderRequestWithExpiredSessionIs401(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	req := httptest.NewRequest(http.MethodPost, "/admin/engines/1/models/action", nil)
	req.Header.Set(csrfHeaderName, "stale-token")

	if rec := serve(setupRouter(), req); rec.Code != http.StatusUnauthorized {
		t.Errorf("status %d, want 401", rec.Code)
	}
}

// A live session with the wrong token is the actual forgery signal and must
// keep failing closed.
func TestWrongTokenWithLiveSessionIsStill403(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	req := requestWithSession(t, http.MethodPost, "/admin",
		map[interface{}]interface{}{csrfSessionKey: testCSRF})
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Body = http.NoBody
	req.Header.Set(csrfHeaderName, "not-the-token")

	if rec := serve(setupRouter(), req); rec.Code != http.StatusForbidden {
		t.Errorf("status %d, want 403", rec.Code)
	}
}
