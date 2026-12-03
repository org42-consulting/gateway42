package web

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// The one-time API key page (after Create key and Reset key) renders inside the
// shared layout like every other admin page, escapes what it shows, and is
// never cached: it is the key's only plaintext copy.
func TestAPIKeyPageUsesLayoutAndIsNotCached(t *testing.T) {
	withSessionStore(t)
	initTemplates()
	rec := httptest.NewRecorder()
	testServer().writeAPIKeyPage(rec, adminGet(t, "/register"), "Registration Successful", "<b>client</b>", "sk-test-123")

	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"/static/gateway42.css",   // shared stylesheet, not a bare fragment
		"Registration Successful", // heading
		"sk-test-123",             // the key itself
		"&lt;b&gt;client&lt;/b&gt;",
		`href="/admin/clients"`, // back to the client list
	} {
		if !strings.Contains(body, want) {
			t.Errorf("key page missing %q", want)
		}
	}
	if strings.Contains(body, "<b>client</b>") {
		t.Error("client name rendered unescaped")
	}
}
