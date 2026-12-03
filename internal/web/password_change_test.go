package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Tests for the admin default-password guard: auth.IsDefaultPassword /
// Store.MustChangePassword / SetMustChangePassword (internal/store) and the
// requirePasswordChanged redirect applied by the admin panel (handlers.go).

// With the flag set, the admin panel must hand the admin to the settings page
// — where the change-password form lives — instead of serving the dashboard.
// The settings page itself is deliberately not guarded: it hosts the only form
// that can clear the flag, so guarding it would make the redirect loop onto
// itself with no exit. Once the flag is cleared the panel serves normally.
func TestPasswordChangeRedirectGuard(t *testing.T) {
	withSessionStore(t)
	withTestDB(t)
	initTemplates()

	st.SetMustChangePassword(true)

	rec := httptest.NewRecorder()
	setupRouter().ServeHTTP(rec, requestWithSession(t, http.MethodGet, "/admin/panel",
		map[interface{}]interface{}{"admin": true}))
	if rec.Code != http.StatusFound {
		t.Fatalf("flag set: GET /admin/panel = %d, want 302 (body: %.300s)", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != changePasswordPage {
		t.Errorf("Location = %q, want %q (the change-password form's page)", loc, changePasswordPage)
	}

	// The redirect target must stay reachable while the flag is set.
	rec = httptest.NewRecorder()
	setupRouter().ServeHTTP(rec, requestWithSession(t, http.MethodGet, "/admin/settings-page",
		map[interface{}]interface{}{"admin": true}))
	if rec.Code != http.StatusOK {
		t.Fatalf("flag set: GET /admin/settings-page = %d, want 200 (guarding it would loop the redirect)", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `<h2>Change Admin Password</h2>`) {
		t.Error("the change-password form is missing from the settings page")
	}

	st.SetMustChangePassword(false)

	rec = httptest.NewRecorder()
	setupRouter().ServeHTTP(rec, requestWithSession(t, http.MethodGet, "/admin/panel",
		map[interface{}]interface{}{"admin": true}))
	if rec.Code != http.StatusOK {
		t.Fatalf("flag cleared: GET /admin/panel = %d, want 200 (body: %.300s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `<h2>Inference Engine Status</h2>`) {
		t.Error("the cleared-flag panel rendered no dashboard content")
	}
}
