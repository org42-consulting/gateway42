package web

import (
	"database/sql"
	"gateway42/internal/store"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Token usage is derived from the request log rather than captured separately,
// so these tests cover both halves: the SQL aggregate that decides what the
// panel is allowed to claim, and the reshape into the nested rows the template
// walks.

func TestHumanNumKeepsThreeSignificantFigures(t *testing.T) {
	for _, tc := range []struct {
		in   int
		want string
	}{
		{0, "0"},
		{1, "1"},
		{999, "999"},
		{1000, "1.00K"},
		{3100, "3.10K"},
		{12_345, "12.3K"},
		{88_200, "88.2K"},
		{100_300, "100K"},
		{402_110, "402K"},
		{1_284_500, "1.28M"},
		{12_340_000, "12.3M"},
		{123_400_000, "123M"},
	} {
		if got := humanNum(tc.in); got != tc.want {
			t.Errorf("humanNum(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestUsageBarClassQuantizesAgainstTheLargestClient(t *testing.T) {
	for _, tc := range []struct {
		name        string
		tokens, max int
		want        string
	}{
		{"largest", 1000, 1000, "ub-100"},
		{"exact third", 333, 1000, "ub-30"},
		{"floors to a visible sliver", 5, 1000, "ub-10"},
		{"zero gets no bar", 0, 1000, "ub-0"},
		// Every client spent zero: division by the (zero) maximum would be a
		// divide-by-zero panic with signed integers.
		{"empty set gets no bar", 0, 0, "ub-0"},
	} {
		if got := usageBarClass(tc.tokens, tc.max); got != tc.want {
			t.Errorf("%s: usageBarClass(%d, %d) = %q, want %q", tc.name, tc.tokens, tc.max, got, tc.want)
		}
	}
}

func TestUsageWindowForRejectsUnknownKeys(t *testing.T) {
	for _, key := range []string{"24h", "7d", "30d"} {
		if got := usageWindowFor(key); got != key {
			t.Errorf("usageWindowFor(%q) = %q, want it accepted unchanged", key, got)
		}
	}
	// The value arrives from a query string and reaches a SQL comparison, so
	// anything outside the allow-list must collapse to the default rather than
	// be parsed or passed through.
	for _, key := range []string{"", "7D", "week", "1=1' OR", "999d", "7"} {
		if got := usageWindowFor(key); got != usageWindowDefault {
			t.Errorf("usageWindowFor(%q) = %q, want the default %q", key, got, usageWindowDefault)
		}
	}
}

func TestBuildUsagePanelGroupsModelsUnderTheirClient(t *testing.T) {
	rows := []store.UsageRow{
		{UserName: "big", Model: "qwen3:8b", Requests: 10, InTokens: 1000, OutTokens: 500,
			UserID: sql.NullInt64{Int64: 1, Valid: true}, Status: sql.NullString{String: "active", Valid: true}},
		{UserName: "big", Model: "llama3.2", Requests: 4, InTokens: 200, OutTokens: 100, Streamed: 2, Unreported: 1,
			UserID: sql.NullInt64{Int64: 1, Valid: true}, Status: sql.NullString{String: "active", Valid: true}},
		{UserName: "ghost", Model: "(unknown)", Requests: 3, InTokens: 0, OutTokens: 0, Unreported: 3},
	}

	p := buildUsagePanel(rows, "7d", 5)

	if p.Window != "7d" || p.WindowLabel != "7 days" {
		t.Errorf("window = %q/%q, want 7d/\"7 days\"", p.Window, p.WindowLabel)
	}
	if p.KnownClients != 5 {
		t.Errorf("KnownClients = %d, want 5", p.KnownClients)
	}
	if len(p.Clients) != 2 {
		t.Fatalf("got %d clients, want 2", len(p.Clients))
	}

	big := p.Clients[0]
	if big.Name != "big" {
		t.Errorf("ranked first = %q, want the client with the largest total", big.Name)
	}
	if big.Requests != 14 || big.InTokens != 1200 || big.OutTokens != 600 || big.Total() != 1800 {
		t.Errorf("big totals = %d req / %d in / %d out, want 14 / 1200 / 600 (total 1800)",
			big.Requests, big.InTokens, big.OutTokens)
	}
	if big.Streamed != 2 || big.Unreported != 1 {
		t.Errorf("big streamed/unreported = %d/%d, want 2/1", big.Streamed, big.Unreported)
	}
	if !big.Registered || big.Status != "active" {
		t.Errorf("big registered/status = %v/%q, want true/active", big.Registered, big.Status)
	}
	if len(big.Models) != 2 || big.Models[0].Model != "qwen3:8b" {
		t.Errorf("big models = %+v, want the query's two rows in order", big.Models)
	}
	// 1800 of 1800 is the whole scale.
	if big.Bar != "ub-100" {
		t.Errorf("big bar = %q, want ub-100", big.Bar)
	}

	ghost := p.Clients[1]
	if ghost.Registered {
		t.Error("an unjoined client name must not read as registered")
	}
	if ghost.Bar != "ub-0" {
		t.Errorf("ghost bar = %q, want ub-0 for a client that spent nothing", ghost.Bar)
	}

	if p.Totals.Clients != 2 || p.Totals.Requests != 17 || p.Totals.InTokens != 1200 ||
		p.Totals.OutTokens != 600 || p.Totals.Unreported != 4 {
		t.Errorf("totals = %+v, want 2 clients / 17 req / 1200 in / 600 out / 4 unreported", p.Totals)
	}
}

func TestBuildUsagePanelWithNoRows(t *testing.T) {
	p := buildUsagePanel(nil, "24h", 3)
	if len(p.Clients) != 0 {
		t.Errorf("got %d clients from no rows, want 0", len(p.Clients))
	}
	if p.Totals.Clients != 0 || p.Totals.Total() != 0 {
		t.Errorf("totals = %+v, want zeros", p.Totals)
	}
	if p.WindowLabel != "24 hours" {
		t.Errorf("WindowLabel = %q, want \"24 hours\"", p.WindowLabel)
	}
}

// seedRequestLog writes one request_logs row straight through the writer pool,
// bypassing the async queue so the read below is not racing a background flush.
func seedRequestLog(t *testing.T, ts, path, userName, modelServed, modelRequested string, in, out, streamed int) {
	t.Helper()
	_, err := db.Exec(
		`INSERT INTO request_logs(ts, method, path, client_ip, user_name, status_code,
			model_served, model_requested, in_tokens, out_tokens, streamed)
		VALUES(?,?,?,?,?,?, ?,?,?,?,?)`,
		ts, "POST", path, "10.0.0.1", userName, 200,
		modelServed, modelRequested, in, out, streamed)
	if err != nil {
		t.Fatalf("seed request log: %v", err)
	}
}

func TestUsagePanelRendersIntoTheDashboard(t *testing.T) {
	initTemplates()
	tmpl := tmpls["dashboard"]
	if tmpl == nil {
		t.Fatal("dashboard template not registered")
	}

	panel := buildUsagePanel([]store.UsageRow{
		{UserName: "claude-code", Model: "qwen3-coder:30b", Requests: 142,
			InTokens: 1_001_200, OutTokens: 244_900, Streamed: 120},
		{UserName: "claude-code", Model: "llama3.2:latest", Requests: 33,
			InTokens: 283_300, OutTokens: 67_580, Unreported: 4},
		{UserName: "legacy-bot", Model: "(unknown)", Requests: 27, Unreported: 27},
	}, "7d", 7)

	var sb strings.Builder
	err := tmpl.ExecuteTemplate(&sb, "base.html", DashboardData{
		BaseData: BaseData{CurrentPath: "/admin/panel", CSRFToken: "tok"},
		Usage:    panel,
	})
	if err != nil {
		t.Fatalf("render dashboard with usage: %v", err)
	}
	out := sb.String()

	for _, want := range []string{
		`<h2>Token usage by client</h2>`,
		`/admin/panel?usage=24h`,
		`class="page-btn is-current">7 days<`,
		`class="usage-client">claude-code<`,
		`ub-100`,
		// 1_001_200 + 244_900 + 283_300 + 67_580 across two model rows, and
		// the client total the panel ranks on.
		`1.25M`, `351K`, `1.60M`,
		`31 unreported`,
		`2 of 7 clients`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered dashboard missing %q", want)
		}
	}

	// A deleted client is labelled rather than silently dropped.
	if !strings.Contains(out, `DELETED`) {
		t.Error("an unregistered client name rendered without its DELETED badge")
	}
	// The bar width has to arrive as a quantized class. A style attribute is
	// how a computed percentage would get here, and static_css_test bans it.
	if strings.Contains(out, `style=`) {
		t.Error("a style attribute reached the rendered dashboard")
	}
}

func TestUsagePanelRendersWithoutUsage(t *testing.T) {
	initTemplates()
	var sb strings.Builder
	err := tmpls["dashboard"].ExecuteTemplate(&sb, "base.html", DashboardData{
		BaseData: BaseData{CurrentPath: "/admin/panel", CSRFToken: "tok"},
	})
	if err != nil {
		t.Fatalf("render dashboard with nil usage: %v", err)
	}
	if !strings.Contains(sb.String(), "Usage could not be read") {
		t.Error("a nil usage panel rendered no explanation")
	}
}

// Through the real router rather than the view model directly, because that is
// the only path that exercises the window parameter, the query, and the handler
// that ties them together.

func adminPanel(t *testing.T, target string) *httptest.ResponseRecorder {
	t.Helper()
	r := requestWithSession(t, http.MethodGet, target, map[interface{}]interface{}{"admin": true})
	rec := httptest.NewRecorder()
	setupRouter().ServeHTTP(rec, r)
	return rec
}

func TestAdminPanelShowsTokenUsage(t *testing.T) {
	initTemplates()
	withTestDB(t)
	withSessionStore(t)

	if err := st.CreateUser("claude-code", "k1", 30); err != nil {
		t.Fatalf("createUser: %v", err)
	}
	recent := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	stale := time.Now().UTC().Add(-48 * time.Hour).Format(time.RFC3339)
	seedRequestLog(t, recent, "/v1/chat/completions", "claude-code", "qwen3:8b", "qwen3:8b", 10_000, 2_500, 1)
	seedRequestLog(t, stale, "/v1/chat/completions", "claude-code", "qwen3:8b", "qwen3:8b", 999_999, 999_999, 0)

	rec := adminPanel(t, "/admin/panel?usage=24h")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %.500s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()

	if !strings.Contains(body, "<h2>Token usage by client</h2>") {
		t.Error("the token usage panel did not render")
	}
	if !strings.Contains(body, `class="usage-client">claude-code<`) {
		t.Error("the active client is missing from the panel")
	}
	// 10_000 + 2_500 = 12_500 → 12.5K. The 48h row's million tokens must not
	// appear at this window.
	if !strings.Contains(body, "12.5K") {
		t.Errorf("the window's token total is missing; body has no 12.5K")
	}
	if strings.Contains(body, "2.00M") || strings.Contains(body, "1.99M") {
		t.Error("a request outside the 24h window was counted")
	}
	if !strings.Contains(body, `class="page-btn is-current">24 hours<`) {
		t.Error("the 24h control is not marked current")
	}
	if strings.Contains(body, "No chat requests") {
		t.Error("the panel reported no traffic despite a row inside the window")
	}
}

func TestAdminPanelUsageWindowFallsBackToTheDefault(t *testing.T) {
	initTemplates()
	withTestDB(t)
	withSessionStore(t)

	// An attacker-controlled query string that is not a known window must not
	// reach SQL as anything but the default's cutoff.
	rec := adminPanel(t, "/admin/panel?usage=1%27%20OR%20%271%27%3D%271")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Last 7 days of chat traffic") {
		t.Error("an unknown window did not fall back to the 7-day default")
	}
	if !strings.Contains(body, `class="page-btn is-current">7 days<`) {
		t.Error("the 7-day control is not marked current after the fallback")
	}
}

func TestAdminPanelUsageEmptyWindow(t *testing.T) {
	initTemplates()
	withTestDB(t)
	withSessionStore(t)

	if err := st.CreateUser("idle-client", "k1", 10); err != nil {
		t.Fatalf("createUser: %v", err)
	}
	seedRequestLog(t, time.Now().UTC().Add(-48*time.Hour).Format(time.RFC3339),
		"/v1/chat/completions", "idle-client", "qwen3:8b", "qwen3:8b", 500, 100, 0)

	rec := adminPanel(t, "/admin/panel?usage=24h")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "No chat requests in the last 24 hours") {
		t.Error("a window with no completions did not say so")
	}
}

// seedRequestLogEngine is seedRequestLog for a request served by engine.
func seedRequestLogEngine(t *testing.T, ts, engineName, model string, in, out int) {
	t.Helper()
	_, err := db.Exec(
		`INSERT INTO request_logs(ts, method, path, client_ip, user_name, status_code,
			model_served, model_requested, in_tokens, out_tokens, streamed, engine_name)
		VALUES(?,?,?,?,?,?, ?,?,?,?,?,?)`,
		ts, "POST", "/v1/chat/completions", "10.0.0.1", "cc", 200, model, model, in, out, 0, engineName)
	if err != nil {
		t.Fatalf("seed request log: %v", err)
	}
}

func seedRenderBy(t *testing.T, at time.Time, engineName, user string, status, ms int) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO request_logs(ts, method, path, client_ip, user_name, status_code, engine_name, duration_ms)
		VALUES (?,?,?,?,?,?,?,?)`, at.UTC().Format(time.RFC3339), "POST", "/v1/images/generations", "10.0.0.1", user, status, engineName, ms); err != nil {
		t.Fatal(err)
	}
}

func TestImageUsageTab(t *testing.T) {
	imageEngine(t, mfluxHealth)
	page := serveEngines(t, adminGet(t, "/admin/engines/usage?engine=3")).Body.String()
	if !strings.Contains(page, "Renders through gateway42") || !strings.Contains(page, "No renders in the last 30 days.") {
		t.Fatalf("empty tab:\n%s", between(page, `id="engine-usage"`, `</main>`))
	}
	if strings.Contains(page, "Loading usage") {
		t.Error("an image engine gets oMLX's usage shell")
	}

	now := time.Now()
	today, yesterday := now.Add(-time.Minute), now.Add(-25*time.Hour)
	seedRenderBy(t, today, "mfluxible", "alice", 200, 9000)
	seedRenderBy(t, today, "mfluxible", "alice", 200, 10600)
	seedRenderBy(t, today, "mfluxible", "bob", 500, 100)
	seedRenderBy(t, today, "mfluxible", "", 200, 6000)
	seedRenderBy(t, yesterday, "mfluxible", "alice", 200, 8000)
	seedRenderBy(t, now.Add(-40*24*time.Hour), "mfluxible", "alice", 200, 1000) // past 30 days
	seedRenderBy(t, today, "flux-two", "carol", 200, 1000)
	page = serveEngines(t, adminGet(t, "/admin/engines/usage?engine=3")).Body.String()
	for _, want := range []string{"Renders through gateway42", "Per day", "Per client", today.Format("Mon 2 Jan"), yesterday.Format("Mon 2 Jan"),
		`<span class="ov-value">5</span>`, `<span class="ov-value">1</span>`, `<span class="ov-value">8.4 s</span>`,
		"alice", "bob", "unknown client"} {
		if !strings.Contains(page, want) {
			t.Errorf("tab lacks %q", want)
		}
	}
	for _, gone := range []string{"carol", "No renders in the last 30 days."} {
		if strings.Contains(page, gone) {
			t.Errorf("tab shows %q", gone)
		}
	}
	// Per client: most renders first.
	if a, b := strings.Index(page, ">alice<"), strings.Index(page, ">bob<"); a < 0 || b < 0 || a > b {
		t.Errorf("alice at %d, bob at %d: want alice first", a, b)
	}
}
