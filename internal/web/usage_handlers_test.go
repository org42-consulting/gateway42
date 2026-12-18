package web

import (
	"encoding/csv"
	"net/http"
	"strings"
	"testing"
	"time"
)

func usageSetup(t *testing.T) http.Handler {
	t.Helper()
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	_, r := oneServer(t)
	return r
}

// seedUse writes one request_logs row straight through the writer pool.
func seedUse(t *testing.T, at time.Time, path, user, served, requested, engine string, status, in, out int, upstream string) {
	t.Helper()
	if path == "" {
		path = "/v1/chat/completions"
	}
	if _, err := db.Exec(`INSERT INTO request_logs(ts, method, path, client_ip, user_name, status_code,
			model_served, model_requested, engine_name, in_tokens, out_tokens, upstream_error)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, at.UTC().Format(time.RFC3339), "POST", path, "10.0.0.1", user, status,
		served, requested, engine, in, out, upstream); err != nil {
		t.Fatal(err)
	}
}

func usageGet(t *testing.T, r http.Handler, target string) string {
	t.Helper()
	rec := serve(r, adminGet(t, target))
	if rec.Code != 200 {
		t.Fatalf("GET %s: %d %s", target, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func TestUsagePageAdminOnly(t *testing.T) {
	r := usageSetup(t)
	for _, target := range []string{"/admin/usage", "/admin/usage.csv"} {
		rec := serve(r, requestWithSession(t, http.MethodGet, target, map[interface{}]interface{}{}))
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" {
			t.Errorf("%s without a session: %d to %q", target, rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestUsagePageShowsTheFigures(t *testing.T) {
	r := usageSetup(t)
	hourAgo := time.Now().Add(-time.Hour)
	seedUse(t, hourAgo, "", "alice", "qwen3", "", "omlx", 200, 1200, 300, "")
	seedUse(t, hourAgo, "/v1/images/generations", "bob", "flux2-klein-4b", "", "mfluxible", 200, 0, 0, "")
	body := usageGet(t, r, "/admin/usage")
	for _, want := range []string{
		`<h1 class="page-title">Traffic through gateway42</h1>`,
		`data-period="7d" aria-current="true"`,
		`href="/admin/usage" class="active" aria-current="page"`,
		`href="/admin/usage.csv?period=7d"`,
		"Requests", "Input tokens", "Output tokens", "Renders", "Failed", "Unreported",
		`id="usage-clients-h">Clients`, `id="usage-models-h">Models`, `id="usage-engines-h">Engines`,
		"alice", "bob", "qwen3", "flux2-klein-4b", "omlx", "mfluxible",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if n := strings.Count(body, `<th scope="row" class="hm-day">`); n != 7 {
		t.Errorf("heatmap rows = %d, want 7", n)
	}
}

func TestUsagePageFilters(t *testing.T) {
	if l := time.Now(); l.Hour() == 0 && l.Minute() < 2 {
		t.Skip("too close to local midnight for a row a minute ago to be today")
	}
	r := usageSetup(t)
	recent := time.Now().Add(-time.Minute)
	seedUse(t, recent, "", "a", "m1", "", "omlx", 200, 10, 10, "")
	seedUse(t, recent, "", "a", "m1", "", "omlx", 200, 10, 10, "")
	seedUse(t, recent, "", "b", "m2", "", "omlx", 200, 10, 10, "")
	body := usageGet(t, r, "/admin/usage?client=a&period=today")
	if !strings.Contains(body, `<option value="a" selected>a</option>`) || !strings.Contains(body, `data-period="today" aria-current="true"`) {
		t.Errorf("the filter is not kept")
	}
	if !strings.Contains(body, `<span class="ov-label">Requests</span><span class="ov-value">2</span>`) {
		t.Errorf("Requests tile is not narrowed to client a:\n%s", between(body, `class="hl-tiles"`, `</section>`))
	}
	body = usageGet(t, r, "/admin/usage?client=zz")
	if !strings.Contains(body, `<option value="zz" selected>zz</option>`) || !strings.Contains(body, "Nothing went through gateway42 in this period.") {
		t.Errorf("an unknown client is not shown as chosen and empty")
	}
}

func TestUsageKeepsDeletedClientsAndEngines(t *testing.T) {
	r := usageSetup(t)
	seedUse(t, time.Now().Add(-2*time.Hour), "", "gone-client", "m", "", "old-engine", 200, 5, 5, "")
	body := usageGet(t, r, "/admin/usage")
	for _, want := range []string{`<option value="gone-client">gone-client</option>`, `<option value="old-engine">old-engine</option>`,
		`<td class="usage-name">gone-client</td>`, `<td class="usage-name">old-engine</td>`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

func TestUsagePageWhenTheLogCannotBeRead(t *testing.T) {
	r := usageSetup(t)
	breakReads(t)
	body := usageGet(t, r, "/admin/usage")
	if !strings.Contains(body, "Cannot read the request log") || strings.Contains(body, `class="hl-tiles"`) {
		t.Errorf("a broken log shows figures or no reason")
	}
}

func usageCSV(t *testing.T, r http.Handler, target string) ([][]string, http.Header) {
	t.Helper()
	rec := serve(r, adminGet(t, target))
	if rec.Code != 200 {
		t.Fatalf("GET %s: %d", target, rec.Code)
	}
	rows, err := csv.NewReader(rec.Body).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return rows, rec.Header()
}

func TestUsageCSV(t *testing.T) {
	r := usageSetup(t)
	at := time.Now().Add(-26 * time.Hour)
	day := at.In(time.Local).Format("2006-01-02")
	seedUse(t, at, "", "a", "m", "", "omlx", 200, 10, 5, "")
	seedUse(t, at, "", "a", "m", "", "omlx", 429, 0, 0, "")
	seedUse(t, at, "", "a", "m", "", "omlx", 502, 0, 0, "engine down")
	seedUse(t, at, "/v1/images/generations", "b", "flux", "", "mfluxible", 200, 0, 0, "")
	st.CountRateLimited("a", at)
	if err := st.FlushRateLimited(); err != nil {
		t.Fatal(err)
	}
	rows, h := usageCSV(t, r, "/admin/usage.csv?period=7d")
	if got := strings.Join(rows[0], ","); got != "day,client,model,engine,requests,renders,input_tokens,output_tokens,unreported,failed,refused_quota,refused_rate_limit" {
		t.Fatalf("header = %s", got)
	}
	want := [][]string{
		{day, "a", "", "", "0", "0", "0", "0", "0", "0", "0", "1"},
		{day, "a", "m", "omlx", "3", "0", "10", "5", "0", "1", "1", "0"},
		{day, "b", "flux", "mfluxible", "1", "1", "0", "0", "0", "0", "0", "0"},
	}
	if len(rows)-1 != len(want) {
		t.Fatalf("rows = %v", rows)
	}
	for i, w := range want {
		if strings.Join(rows[i+1], ",") != strings.Join(w, ",") {
			t.Errorf("row %d = %v, want %v", i+1, rows[i+1], w)
		}
	}
	if cd := h.Get("Content-Disposition"); !strings.Contains(cd, `filename="gateway42-usage-7d-`+time.Now().Format("20060102")+`.csv"`) {
		t.Errorf("Content-Disposition = %q", cd)
	}
	rows, _ = usageCSV(t, r, "/admin/usage.csv?period=7d&model=m")
	if len(rows) != 2 || rows[1][2] != "m" {
		t.Errorf("model scope: %v, want the one m row and no rate-limit row", rows)
	}
}

func TestUsageCSVDefusesFormulas(t *testing.T) {
	r := usageSetup(t)
	at := time.Now().Add(-2 * time.Hour)
	seedUse(t, at, "", "+cmd", "", `=HYPERLINK("x")`, "e", 200, 1, 1, "")
	seedUse(t, at, "", "ok", "-", "", "@e", 200, 1, 1, "")
	rows, _ := usageCSV(t, r, "/admin/usage.csv")
	got := map[string]bool{}
	for _, row := range rows[1:] {
		for _, c := range row[1:4] {
			got[c] = true
		}
	}
	for _, want := range []string{"'+cmd", `'=HYPERLINK("x")`, "'-", "'@e", "ok", "e"} {
		if !got[want] {
			t.Errorf("no cell %q in %v", want, rows)
		}
	}
}

func TestDashboardLinksToUsage(t *testing.T) {
	r := usageSetup(t)
	if err := st.CreateUser("q", "sk-gw-q", 60); err != nil {
		t.Fatal(err)
	}
	if err := st.SetQuota("q", 1000); err != nil {
		t.Fatal(err)
	}
	body := usageGet(t, r, "/admin/panel?usage=30d")
	if !strings.Contains(body, `href="/admin/usage?period=30d"`) {
		t.Error("the token-usage panel does not link to the Usage page")
	}
	if !strings.Contains(body, "A day's quota runs from midnight UTC, which is "+quotaResetLocal(time.Now(), time.Local)+" here.") {
		t.Errorf("the quota panel does not say its day is UTC:\n%s", between(body, "Token Quotas", "</table>"))
	}
	ams := amsterdam(t)
	if got := quotaResetLocal(time.Date(2026, 12, 18, 10, 0, 0, 0, ams), ams); got != "01:00" {
		t.Errorf("winter = %s, want 01:00", got)
	}
	if got := quotaResetLocal(time.Date(2026, 7, 1, 10, 0, 0, 0, ams), ams); got != "02:00" {
		t.Errorf("summer = %s, want 02:00", got)
	}
}

func TestEngineUsageTabsLinkToUsage(t *testing.T) {
	imageEngine(t, mfluxHealth)
	page := serveEngines(t, adminGet(t, "/admin/engines/usage?engine=3")).Body.String()
	if !strings.Contains(page, `href="/admin/usage?period=30d&amp;engine=mfluxible"`) {
		t.Errorf("the image Usage tab does not link to the Usage page:\n%s", between(page, `id="ru-h"`, `</section>`))
	}
}

func TestOMLXUsageTabLinksToUsage(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	srv, _ := usageOMLX(t, 0, usageBody)
	withUsageEngine(t, srv)
	body := usagePage(t, "")
	if !strings.Contains(body, `href="/admin/usage?period=30d&amp;engine=studio"`) || !strings.Contains(body, "oMLX's own count") {
		t.Errorf("the oMLX Usage tab does not say it is oMLX's own count and link the Usage page")
	}
}

func TestUsageHeatmapAndOutcomeMarkup(t *testing.T) {
	r := usageSetup(t)
	seedUse(t, time.Now().Add(-time.Hour), "", "alice", "qwen3", "", "omlx", 200, 100, 10, "")
	body := usageGet(t, r, "/admin/usage")
	for _, want := range []string{
		// A fixed-layout table takes its widths from the first row: the day column's is set there.
		`<th scope="col" class="hm-day"><span class="sr-only">Day</span></th>`,
		// The note under its outcome, not run on after it.
		`<span class="usage-outcome-note">turned away before the request log, so not in Requests</span>`,
		// Each filter wraps as one: a label never ends a line on a phone with its select on the next.
		`<span class="usage-pick"><label for="usage-client">Client</label>`,
		`<span class="usage-pick"><label for="usage-engine">Engine</label>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("no %s", want)
		}
	}
}

// A request the engine answered without token counts is not a zero-token
// request: the boards say how many there were, as the dashboard does, and
// never let 0 stand for "not reported".
func TestUsageBoardsShowUnreported(t *testing.T) {
	r := usageSetup(t)
	seedUse(t, time.Now().Add(-time.Hour), "", "bob", "qwen3", "", "omlx", 200, 0, 0, "")
	seedUse(t, time.Now().Add(-2*time.Hour), "", "bob", "qwen3", "", "omlx", 200, 0, 0, "")
	body := usageGet(t, r, "/admin/usage")
	// Once on each board: Clients, Models, Engines.
	if n := strings.Count(body, `<span class="text-hint usage-note">2 unreported</span>`); n != 3 {
		t.Errorf("%d boards say 2 unreported, want 3", n)
	}
}
