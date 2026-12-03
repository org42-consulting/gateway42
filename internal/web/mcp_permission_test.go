package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// Tests for the per-key MCP permission under Registered Clients:
// handleSetMCP (POST /admin/set-mcp/{uid}) and its column on the dashboard.

// postSetMCP posts the set-mcp form for uid through the full router, so the
// CSRF layer runs, from an admin session holding testCSRF.
func postSetMCP(t *testing.T, uid, value, csrf string) *httptest.ResponseRecorder {
	t.Helper()
	seed := requestWithSession(t, http.MethodGet, "/", map[interface{}]interface{}{"admin": true, csrfSessionKey: testCSRF})
	form := url.Values{"_csrf": {csrf}}
	if value != "" {
		form.Set("mcp", value)
	}
	r := httptest.NewRequest(http.MethodPost, "/admin/set-mcp/"+uid, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range seed.Cookies() {
		r.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	setupRouter().ServeHTTP(rec, r)
	return rec
}

func TestSetMCPPermission(t *testing.T) {
	withSessionStore(t)
	withTestDB(t)
	initTemplates()
	if err := st.CreateUser("agent", "sk-gw-agent", 10); err != nil {
		t.Fatal(err)
	}
	u, _ := st.UserByAPIKey("sk-gw-agent")
	if u == nil || u.MCPEnabled {
		t.Fatalf("a new client must start with MCP off: %+v", u)
	}
	uid := "1"

	// The Clients page shows the column, off.
	rec := httptest.NewRecorder()
	setupRouter().ServeHTTP(rec, requestWithSession(t, http.MethodGet, "/admin/clients", map[interface{}]interface{}{"admin": true}))
	body := rec.Body.String()
	if !strings.Contains(body, "MCP tools</th>") || !strings.Contains(body, `action="/admin/set-mcp/1"`) || !strings.Contains(body, `name="mcp" value="on"`) {
		t.Fatalf("Clients page lacks the MCP control in its off state (status %d)", rec.Code)
	}

	if rec := postSetMCP(t, uid, "on", testCSRF); rec.Code != http.StatusFound {
		t.Fatalf("set on: %d %s", rec.Code, rec.Body.String())
	}
	if u, _ := st.UserByAPIKey("sk-gw-agent"); u == nil || !u.MCPEnabled {
		t.Fatal("mcp=on did not enable MCP")
	}
	// Idempotent: on again stays on (no flip).
	postSetMCP(t, uid, "on", testCSRF)
	if u, _ := st.UserByAPIKey("sk-gw-agent"); u == nil || !u.MCPEnabled {
		t.Fatal("a second mcp=on turned MCP off")
	}

	if rec := postSetMCP(t, uid, "off", testCSRF); rec.Code != http.StatusFound {
		t.Fatalf("set off: %d", rec.Code)
	}
	if u, _ := st.UserByAPIKey("sk-gw-agent"); u == nil || u.MCPEnabled {
		t.Fatal("mcp=off did not disable MCP")
	}

	if rec := postSetMCP(t, uid, "maybe", testCSRF); rec.Code != http.StatusBadRequest {
		t.Errorf("bad value: %d, want 400", rec.Code)
	}
	if rec := postSetMCP(t, "999", "on", testCSRF); rec.Code != http.StatusNotFound {
		t.Errorf("unknown user: %d, want 404", rec.Code)
	}
	if rec := postSetMCP(t, uid, "on", "wrong"); rec.Code != http.StatusForbidden {
		t.Errorf("bad CSRF token: %d, want 403", rec.Code)
	}
	if u, _ := st.UserByAPIKey("sk-gw-agent"); u == nil || u.MCPEnabled {
		t.Fatal("a rejected request changed the permission")
	}
}

func TestSetMCPRequiresAdmin(t *testing.T) {
	withSessionStore(t)
	withTestDB(t)
	if err := st.CreateUser("agent", "sk-gw-agent", 10); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/admin/set-mcp/1", strings.NewReader("mcp=on"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	setupRouter().ServeHTTP(rec, r)
	if u, _ := st.UserByAPIKey("sk-gw-agent"); u == nil || u.MCPEnabled {
		t.Fatalf("an anonymous request enabled MCP (status %d)", rec.Code)
	}
}
