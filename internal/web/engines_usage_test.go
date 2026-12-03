package web

import (
	"gateway42/internal/engine"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const usageBody = `{"range":"7d","start":"2026-11-27","end":"2026-12-03","timezone":"Europe/Amsterdam","retention_days":30,
	"enabled":true,"available":true,
	"totals":{"requests":433,"prompt_tokens":74532431,"completion_tokens":88089,"cached_tokens":73827251,"total_tokens":74620520,
		"cache_efficiency":0.99,"generation_tps":52.8,"prefill_tps":266.2,"average_request_seconds":9.97},
	"models":[{"model_id":"gemma","requests":13,"total_tokens":10150},{"model_id":"Inkling","requests":420,"total_tokens":74610370}],
	"heatmap":[{"date":"2026-12-03","tokens":[0,0,0,0,0,0,0,0,0,100,50,0,0,0,0,0,0,0,0,0,0,0,0,0]}],
	"daily":[{"date":"2026-12-02","requests":3,"total_tokens":500,"cache_efficiency":0.5},{"date":"2026-12-03","requests":5,"total_tokens":1000}]}`

// usageOMLX serves /admin/api/usage with body (or status when non-zero) and
// records the range it was asked for.
func usageOMLX(t *testing.T, status int, body string) (*httptest.Server, *string) {
	t.Helper()
	var mu sync.Mutex
	var asked string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/admin/api/usage" {
			mu.Lock()
			asked = r.URL.Query().Get("range")
			mu.Unlock()
			if status != 0 {
				w.WriteHeader(status)
				return
			}
			w.Write([]byte(body))
			return
		}
		w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &asked
}

func withUsageEngine(t *testing.T, srv *httptest.Server) {
	t.Helper()
	ec := engine.Config{ID: 1, Name: "studio", Type: engine.TypeOMLX, BaseURL: srv.URL, APIKey: liveKey}
	useEngines(t, []engine.Config{ec}, map[int]engine.Engine{1: engine.NewAdapter(ec, 2)})
}

// usagePage returns the Usage tab's page shell followed by the usage
// fragment its script loads, for the same query.
func usagePage(t *testing.T, q string) string {
	t.Helper()
	rec := serveEngines(t, adminGet(t, "/admin/engines/usage?engine=1"+q))
	if rec.Code != 200 {
		t.Fatalf("usage page: %d", rec.Code)
	}
	frag := serveEngines(t, adminGet(t, "/admin/engines/1/usage?x=1"+q))
	if frag.Code != 200 {
		t.Fatalf("usage fragment: %d", frag.Code)
	}
	return rec.Body.String() + frag.Body.String()
}

func TestUsageTabRenders(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	srv, _ := usageOMLX(t, 0, usageBody)
	withUsageEngine(t, srv)
	hourAgo := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	seedRequestLogEngine(t, hourAgo, "studio", "Inkling", 1200, 300)
	// The same model name on another engine is that engine's traffic, not this one's.
	seedRequestLogEngine(t, hourAgo, "other", "Inkling", 50000, 0)
	body := usagePage(t, "&range=7d")
	for _, want := range []string{"433", "99%", "All traffic to this oMLX server", "Via gateway42", "Kept for 30 days", "Europe/Amsterdam", `aria-current="page">Usage`} {
		if !strings.Contains(body, want) {
			t.Errorf("usage tab lacks %q", want)
		}
	}
	board := between(body, `usage-board"`, `</table>`)
	if i, j := strings.Index(board, "Inkling"), strings.Index(board, "gemma"); i < 0 || j < 0 || i > j {
		t.Errorf("leaderboard not ordered by tokens: %s", board)
	}
	inkling := between(board, "Inkling", "</tr>")
	if !strings.Contains(inkling, "1.50K") {
		t.Errorf("Inkling row lacks gateway42's 1.50K tokens: %s", inkling)
	}
	// gemma went only directly to oMLX: gateway42 relayed none of it, which is 0, not "unknown".
	if gemma := between(board, "gemma", "</tr>"); strings.Contains(gemma, "—") || !strings.Contains(gemma, "<td>0</td>") {
		t.Errorf("gemma row should show 0 via gateway42: %s", gemma)
	}
}

func TestUsageYesterdayNoVia(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	srv, asked := usageOMLX(t, 0, usageBody)
	withUsageEngine(t, srv)
	seedRequestLogEngine(t, time.Now().UTC().Add(-time.Hour).Format(time.RFC3339), "studio", "Inkling", 1200, 300)
	board := between(usagePage(t, "&range=yesterday"), `usage-board"`, `</table>`)
	if *asked != "yesterday" || strings.Contains(board, "1.50K") || !strings.Contains(between(board, "Inkling", "</tr>"), "—") {
		t.Errorf("yesterday: asked %q, board %s", *asked, board)
	}
}

func TestUsageUnknownRange(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	srv, asked := usageOMLX(t, 0, usageBody)
	withUsageEngine(t, srv)
	body := usagePage(t, "&range=1y")
	if *asked != "7d" || !strings.Contains(body, `aria-current="true">7d`) {
		t.Errorf("range=1y: asked %q", *asked)
	}
}

func TestUsageStates(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   string
	}{
		{0, `{"enabled":false,"available":true}`, "Usage statistics are turned off in oMLX"},
		{0, `{"enabled":true,"available":false}`, "Not available on this oMLX version"},
		{404, "", "Not available on this oMLX version"},
		{401, "", "Key rejected"},
	}
	for _, c := range cases {
		withTestDB(t)
		withSessionStore(t)
		initTemplates()
		srv, _ := usageOMLX(t, c.status, c.body)
		withUsageEngine(t, srv)
		if body := usagePage(t, ""); !strings.Contains(body, c.want) {
			t.Errorf("status %d body %s: page lacks %q", c.status, c.body, c.want)
		}
	}
}

func TestHeatBuckets(t *testing.T) {
	for v, want := range map[int64]int{0: 0, 1: 1, 25: 1, 26: 2, 50: 2, 75: 3, 76: 4, 100: 4} {
		if got := heatBucket(v, 100); got != want {
			t.Errorf("heatBucket(%d, 100) = %d, want %d", v, got, want)
		}
	}
}

func TestHeatBucketsZero(t *testing.T) {
	for _, v := range []int64{0, 5} {
		if got := heatBucket(v, 0); got != 0 {
			t.Errorf("heatBucket(%d, 0) = %d, want 0", v, got)
		}
	}
}

func TestUsageSince(t *testing.T) {
	loc := time.FixedZone("CET", 3600)
	now := time.Date(2026, 12, 3, 16, 30, 0, 0, loc)
	cases := map[string]time.Time{
		"today": time.Date(2026, 12, 3, 0, 0, 0, 0, loc),
		"7d":    now.Add(-7 * 24 * time.Hour),
		"30d":   now.Add(-30 * 24 * time.Hour),
		"90d":   now.Add(-90 * 24 * time.Hour),
		"month": time.Date(2026, 12, 1, 0, 0, 0, 0, loc),
	}
	for rng, want := range cases {
		got, ok := usageSince(rng, now, loc)
		if !ok || got != want.UTC().Format(time.RFC3339) {
			t.Errorf("usageSince(%q) = %q %v, want %q", rng, got, ok, want.UTC().Format(time.RFC3339))
		}
	}
	if _, ok := usageSince("yesterday", now, loc); ok {
		t.Error("yesterday has a since, but the store has no end bound")
	}
}
