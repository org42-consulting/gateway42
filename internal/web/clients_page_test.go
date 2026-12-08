package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// Registered clients and Register new client moved from the dashboard to a
// page of their own, Clients, in the sidebar.

func TestClientsPageListsAndRegisters(t *testing.T) {
	withSessionStore(t)
	withTestDB(t)
	initTemplates()
	if err := st.CreateUser("agent", "hk_agentkey", 10); err != nil {
		t.Fatal(err)
	}
	rec := adminPanel(t, "/admin/clients")
	body := rec.Body.String()
	if rec.Code != 200 {
		t.Fatalf("clients page: %d %.300s", rec.Code, body)
	}
	for _, want := range []string{
		`<h2>Registered clients</h2>`, `id="users-table"`, "agent",
		`id="register-client"`, `<h2>Register new client</h2>`, `action="/register"`,
		`<symbol id="i-trash"`, // the row icons travel with the rows
	} {
		if !strings.Contains(body, want) {
			t.Errorf("clients page lacks %q", want)
		}
	}
	nav, _, _ := strings.Cut(body, "</nav>")
	if !strings.Contains(nav, `href="/admin/clients" class="active" aria-current="page">`) || !strings.Contains(nav, "Clients</a>") {
		t.Error("the sidebar has no current Clients item")
	}
}

func TestDashboardHasNoClientSections(t *testing.T) {
	withSessionStore(t)
	withTestDB(t)
	initTemplates()
	if err := st.CreateUser("agent", "hk_agentkey", 10); err != nil {
		t.Fatal(err)
	}
	body := adminPanel(t, "/admin/panel").Body.String()
	for _, gone := range []string{`<h2>Registered clients</h2>`, `id="users-table"`, `action="/register"`, `<symbol id="i-trash"`} {
		if strings.Contains(body, gone) {
			t.Errorf("dashboard still has %q", gone)
		}
	}
	// The header's Register client button now opens the form on Clients.
	if !strings.Contains(body, `href="/admin/clients#register-client"`) {
		t.Error("the dashboard's Register client button does not lead to the Clients page")
	}
}

// TestClientActionsReturnToClientsPage: every client action that redirects
// lands on Clients, where its row is, and the pages it opens lead back there.
func TestClientActionsReturnToClientsPage(t *testing.T) {
	withSessionStore(t)
	withTestDB(t)
	initTemplates()
	if err := st.CreateUser("agent", "hk_agentkey", 10); err != nil {
		t.Fatal(err)
	}
	ws, r := oneServer(t)
	cases := []struct{ name, path string }{
		{"toggle", "/toggle/1"},
		{"mcp", "/admin/set-mcp/1"},
		{"rate limit", "/admin/update-rate-limit/1"},
		{"quota", "/admin/set-quota/1"},
	}
	form := url.Values{"mcp": {"on"}, "rate_limit": {"20"}, "quota_tokens": {"1000"}}
	for _, c := range cases {
		rec := serve(r, adminPost(t, c.path, form))
		if loc := rec.Header().Get("Location"); loc != "/admin/clients" {
			t.Errorf("%s: redirect to %q, want /admin/clients", c.name, loc)
		}
	}
	// Delete goes ahead only once the client's data was exported.
	del := requestWithSession(t, http.MethodPost, "/delete/1", map[interface{}]interface{}{"admin": true, "exported_1": true})
	if loc := serve(r, del).Header().Get("Location"); loc != "/admin/clients" {
		t.Errorf("delete: redirect to %q, want /admin/clients", loc)
	}
	rr := httptest.NewRecorder()
	ws.handleRegister(rr, adminPost(t, "/register", url.Values{"name": {""}}))
	if loc := rr.Header().Get("Location"); loc != "/admin/clients" {
		t.Errorf("register without a name: redirect to %q, want /admin/clients", loc)
	}
	if loc := serve(r, adminGet(t, "/users")).Header().Get("Location"); loc != "/admin/clients" {
		t.Errorf("/users: redirect to %q, want /admin/clients", loc)
	}
	if body := serve(r, adminGet(t, "/confirm-delete/1")).Body.String(); !strings.Contains(body, `<a href="/admin/clients" class="btn btn-outline">Cancel</a>`) {
		t.Error("the delete confirmation's Cancel does not lead back to Clients")
	}
}

func TestClientsPageEmpty(t *testing.T) {
	withSessionStore(t)
	withTestDB(t)
	initTemplates()
	body := adminPanel(t, "/admin/clients").Body.String()
	if !strings.Contains(body, "No clients yet. Register one below.") {
		t.Error("an empty client list shows only its headers")
	}
}
