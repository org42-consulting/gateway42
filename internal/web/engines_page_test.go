package web

import (
	"encoding/json"
	"gateway42/internal/engine"
	"gateway42/internal/omlx"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
)

const liveKey = "sk-omlx-live-secret"

// newLiveOMLX is an oMLX server answering the routes the Engines page reads,
// with 27 GB of model memory used of a 54 GB ceiling.
func newLiveOMLX(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" && r.Header.Get("Authorization") != "Bearer "+liveKey {
			w.WriteHeader(401)
			return
		}
		body, ok := map[string]string{
			"/health":     `{"status":"healthy"}`,
			"/v1/models":  `{"data":[]}`,
			"/api/status": `{"version":"0.7.3","uptime_seconds":273600,"active_requests":2,"waiting_requests":0,"cache_efficiency":63,"avg_prefill_tps":820,"avg_generation_tps":41,"model_memory_used":27000000000,"model_memory_max":50000000000}`,
			"/admin/api/activity": `{"active_models":{"models":[{"id":"qwen3-32b-4bit","active_requests":1,"waiting_requests":0,"idle_seconds":0,"prefilling":[],"generating":[{}]}],
				"model_memory_used":27000000000,"model_memory_max":50000000000,"memory_pressure":{"enabled":true,"soft_bytes":40000000000,"hard_bytes":48000000000,"pressure_level":"normal"}}}`,
			"/v1/models/status":      `{"final_ceiling":54000000000,"models":[{"id":"qwen3-32b-4bit","loaded":true,"resident_estimated_size":18100000000,"pinned":true}]}`,
			"/admin/api/device-info": `{"chip_name":"Apple M3 Ultra","memory_gb":64,"gpu_cores":60}`,
		}[r.URL.Path]
		if !ok {
			w.WriteHeader(404)
			return
		}
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// withLiveEngines installs oMLX engine 1 ("studio", backed by srv) and an
// OpenAI-compatible engine 2 ("cloud").
func withLiveEngines(t *testing.T, srv *httptest.Server) {
	t.Helper()
	om := engine.Config{ID: 1, Name: "studio", Type: engine.TypeOMLX, BaseURL: srv.URL, APIKey: liveKey}
	cc := engine.Config{ID: 2, Name: "cloud", Type: engine.TypeOpenAICompat, BaseURL: "http://127.0.0.1:1"}
	useEngines(t, []engine.Config{om, cc}, map[int]engine.Engine{1: engine.NewAdapter(om, 2), 2: engine.NewAdapter(cc, 2)})
}

func serveEngines(t *testing.T, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	ws := testServer()
	r := mux.NewRouter()
	ws.Routes(r)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestEnginesPageRendersOMLXTabsOnly(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withLiveEngines(t, newLiveOMLX(t))
	rec := serveEngines(t, adminGet(t, "/admin/engines"))
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	tabs := between(body, `class="engine-tabs"`, `</nav>`)
	if !strings.Contains(tabs, "studio") || strings.Contains(tabs, "cloud") {
		t.Errorf("tabs = %q: want the oMLX engine only", tabs)
	}
	for _, want := range []string{"avg since start", "0.7.3", "qwen3-32b-4bit", "27.0 GB", "54.0 GB", "Apple M3 Ultra", `href="/admin/engines"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, liveKey) {
		t.Error("page leaks the engine's API key")
	}
}

func TestEnginesPageUnknownEngineFallsBack(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withLiveEngines(t, newLiveOMLX(t))
	for _, q := range []string{"99", "2", "x"} {
		rec := serveEngines(t, adminGet(t, "/admin/engines?engine="+q))
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `data-engine-id="1"`) {
			t.Errorf("?engine=%s: status %d, first oMLX engine not selected", q, rec.Code)
		}
	}
}

func TestEnginesPageEmptyState(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	cc := engine.Config{ID: 2, Name: "cloud", Type: engine.TypeOpenAICompat, BaseURL: "http://127.0.0.1:1"}
	useEngines(t, []engine.Config{cc}, map[int]engine.Engine{2: engine.NewAdapter(cc, 2)})
	rec := serveEngines(t, adminGet(t, "/admin/engines"))
	if !strings.Contains(rec.Body.String(), "change its type to oMLX") {
		t.Errorf("empty state lacks the wrong-type hint: %s", rec.Body)
	}
}

func TestEnginesPageRequiresAdmin(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	rec := serveEngines(t, httptest.NewRequest(http.MethodGet, "/admin/engines", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" {
		t.Errorf("no session: %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestOverviewJSON(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	withLiveEngines(t, newLiveOMLX(t))
	rec := serveEngines(t, adminGet(t, "/admin/engines/1/overview.json"))
	if rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), liveKey) {
		t.Error("JSON leaks the engine's API key")
	}
	var o omlx.Overview
	if err := json.Unmarshal(rec.Body.Bytes(), &o); err != nil {
		t.Fatal(err)
	}
	if o.State != omlx.StateRunning || o.MemCeiling != 54000000000 || o.EngineName != "studio" {
		t.Errorf("overview = %+v", o)
	}
}

func TestOverviewFragment(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withLiveEngines(t, newLiveOMLX(t))
	rec := serveEngines(t, adminGet(t, "/admin/engines/1/overview"))
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "qwen3-32b-4bit") || strings.Contains(body, "<html") {
		t.Errorf("fragment: %d %q", rec.Code, body)
	}
}

func TestOverviewNonOMLX404(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withLiveEngines(t, newLiveOMLX(t))
	for _, p := range []string{"/admin/engines/2/overview.json", "/admin/engines/99/overview.json", "/admin/engines/2/overview"} {
		if rec := serveEngines(t, adminGet(t, p)); rec.Code != 404 {
			t.Errorf("%s: status %d, want 404", p, rec.Code)
		}
	}
}

func TestOverviewNoSession401(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	withLiveEngines(t, newLiveOMLX(t))
	for _, p := range []string{"/admin/engines/1/overview.json", "/admin/engines/1/overview"} {
		if rec := serveEngines(t, httptest.NewRequest(http.MethodGet, p, nil)); rec.Code != 401 {
			t.Errorf("%s: status %d, want 401", p, rec.Code)
		}
	}
}

// between returns the text of s from the first start to the next end after it.
func between(s, start, end string) string {
	i := strings.Index(s, start)
	if i < 0 {
		return ""
	}
	s = s[i:]
	if j := strings.Index(s, end); j >= 0 {
		return s[:j]
	}
	return s
}

func TestOverviewFragmentDimsLastValuesWhenDown(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	srv := newLiveOMLX(t)
	withLiveEngines(t, srv)
	ws := testServer() // one Server, so one cache across both requests
	r := mux.NewRouter()
	ws.Routes(r)
	get := func() string {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, adminGet(t, "/admin/engines/1/overview"))
		return rec.Body.String()
	}
	get()
	srv.Close()
	var body string
	for range 30 {
		time.Sleep(200 * time.Millisecond)
		if body = get(); strings.Contains(body, "Not answering") {
			break
		}
	}
	if !strings.Contains(body, "Not answering") || !strings.Contains(body, "is-stale") {
		t.Fatalf("down fragment not dimmed: %s", body)
	}
	if !strings.Contains(body, "qwen3-32b-4bit") || !strings.Contains(body, "last values from") {
		t.Errorf("down fragment lost the last values: %s", body)
	}
}

// TestOverviewSectionsAreCards: loaded models, device and checks are cards of
// their own, inside the refreshed fragment, and the Overview tab is not
// wrapped in one big card around them.
func TestOverviewSectionsAreCards(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withLiveEngines(t, newLiveOMLX(t))
	body := serveEngines(t, adminGet(t, "/admin/engines/1/overview")).Body.String()
	for _, c := range []struct{ id, title, inside string }{
		{"ov-models-h", "Loaded models", "qwen3-32b-4bit"},
		{"ov-device-h", "Device", "Apple M3 Ultra"},
		{"ov-checks-h", "Checks", "/health"},
	} {
		card := between(body, `<section class="card ov-card" aria-labelledby="`+c.id+`">`, `</section>`)
		if !strings.Contains(card, `<h2 id="`+c.id+`" class="ov-card-h">`+c.title+`</h2>`) || !strings.Contains(card, c.inside) {
			t.Errorf("%s card: %q", c.title, card)
		}
	}
	page := serveEngines(t, adminGet(t, "/admin/engines")).Body.String()
	if i := strings.Index(page, "engine-overview-card"); i >= 0 && i < strings.Index(page, `id="engine-overview"`) {
		t.Error("the Overview tab is still wrapped in one card")
	}
}
