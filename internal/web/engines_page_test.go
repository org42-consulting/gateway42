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

func TestEnginesPageShowsSelectedEngine(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withLiveEngines(t, newLiveOMLX(t))
	rec := serveEngines(t, adminGet(t, "/admin/engines"))
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `id="eng-name">studio</h1>`) {
		t.Error("the selected engine's name is not the page's title")
	}
	if !strings.Contains(between(body, `aria-label="Engine views"`, `</nav>`), "/admin/engines/models") {
		t.Error("the oMLX engine lacks its Models tab")
	}
	for _, want := range []string{"avg since start", "qwen3-32b-4bit", "27.0 GB", "54.0 GB", "Apple M3 Ultra", `href="/admin/engines"`} {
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
	for _, q := range []string{"99", "x"} {
		rec := serveEngines(t, adminGet(t, "/admin/engines?engine="+q))
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `data-engine-id="1"`) {
			t.Errorf("?engine=%s: status %d, first engine not selected", q, rec.Code)
		}
	}
}

// newLiveMTPLX is an MTPLX server: /health and /metrics in JSON, one model.
func newLiveMTPLX(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.Write([]byte(`{"ok":true,"generation_mode":"mtp","active_requests":0,"requests_completed":41,"requests_cancelled":0,
				"idle_seconds":30,"chip":"Apple M4 Max","unified_memory_bytes":137438953472,"startup":{"started_at":1796376215},
				"memory_plan":{"model_weights_bytes":20161820584},"metal_memory_caps":{"memory_limit_bytes":96636764160}}`))
		case "/metrics":
			w.Write([]byte(`{"latest":{"prompt_tokens":17,"cached_tokens":0,"completion_tokens":16,"decode_tok_s":74.5,"prefill_tok_s":53.3,
				"ttft_s":0.366,"finish_reason":"length","completed_at_s":1796377219,"active_memory_bytes":20330174232,"peak_memory_bytes":21722934356},
				"recent":[{"prompt_tokens":17,"cached_tokens":0,"completion_tokens":16,"decode_tok_s":74.5,"prefill_tok_s":53.3,"ttft_s":0.366,
				"accepted_drafts":11,"drafted_tokens":13}]}`))
		case "/v1/models":
			w.Write([]byte(`{"data":[{"id":"mtplx-inkling-2-mini"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// An OpenAI-compatible engine gets its own page and a live overview, with
// the oMLX-only tabs hidden.
func TestEnginesPageOpenAICompatOverview(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	om := engine.Config{ID: 1, Name: "studio", Type: engine.TypeOMLX, BaseURL: newLiveOMLX(t).URL, APIKey: liveKey}
	mt := engine.Config{ID: 2, Name: "mtplx", Type: engine.TypeOpenAICompat, BaseURL: newLiveMTPLX(t).URL}
	useEngines(t, []engine.Config{om, mt}, map[int]engine.Engine{1: engine.NewAdapter(om, 2), 2: engine.NewAdapter(mt, 2)})

	rec := serveEngines(t, adminGet(t, "/admin/engines?engine=2"))
	if rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `data-engine-id="2"`) {
		t.Fatal("?engine=2 does not select the OpenAI-compatible engine")
	}
	views := between(body, `aria-label="Engine views"`, `</nav>`)
	for _, gone := range []string{"/admin/engines/models", "/admin/engines/usage", "/admin/engines/service"} {
		if strings.Contains(views, gone) {
			t.Errorf("view tabs offer the oMLX-only %s", gone)
		}
	}
	ov := between(body, `id="engine-overview"`, `id="ov-checks-h"`)
	for _, want := range []string{"74 <small>tok/s", "53 <small>tok/s", "Requests", "366 <small>ms", "17 → 16",
		"41 completed", "MTP drafts accepted 85%", "mtplx-inkling-2-mini", "20.3 GB", "96.6 GB", "Apple M4 Max · 128 GB", "last 1 request"} {
		if !strings.Contains(ov, want) {
			t.Errorf("overview lacks %q", want)
		}
	}
	if strings.Contains(ov, "Waiting") || strings.Contains(ov, "GPU cores") {
		t.Error("overview shows oMLX-only figures")
	}

	// The header: figures, but no oMLX service controls.
	head := serveEngines(t, adminGet(t, "/admin/engines/2/header")).Body.String()
	if !strings.Contains(head, "Running") || !strings.Contains(head, "MTPLX") || strings.Contains(head, `data-svc="start"`) {
		t.Errorf("header = %s", head)
	}
}

// The oMLX-only tabs send an OpenAI-compatible engine to its Overview.
func TestEnginesOMLXOnlyTabsRedirectOpenAICompat(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withLiveEngines(t, newLiveOMLX(t))
	for _, tab := range []string{"models", "usage", "service"} {
		rec := serveEngines(t, adminGet(t, "/admin/engines/"+tab+"?engine=2"))
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/admin/engines?engine=2" {
			t.Errorf("%s: %d %q", tab, rec.Code, rec.Header().Get("Location"))
		}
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

// An unknown engine is a 404; an OpenAI-compatible one that is down still
// has an overview, saying so.
func TestOverviewUnknownEngine404(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withLiveEngines(t, newLiveOMLX(t))
	for _, p := range []string{"/admin/engines/99/overview.json", "/admin/engines/99/overview", "/admin/engines/99/header"} {
		if rec := serveEngines(t, adminGet(t, p)); rec.Code != 404 {
			t.Errorf("%s: status %d, want 404", p, rec.Code)
		}
	}
	rec := serveEngines(t, adminGet(t, "/admin/engines/2/overview.json"))
	var o omlx.Overview
	if err := json.Unmarshal(rec.Body.Bytes(), &o); err != nil || rec.Code != 200 {
		t.Fatalf("engine 2: %d %v", rec.Code, err)
	}
	if o.State != omlx.StateDown || o.Kind != omlx.KindOpenAICompat {
		t.Errorf("engine 2 = %q %q, want down openai_compat", o.State, o.Kind)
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
		if body = get(); strings.Contains(body, "is not answering") {
			break
		}
	}
	if !strings.Contains(body, "is not answering") || !strings.Contains(body, "is-stale") {
		t.Fatalf("down fragment not dimmed: %s", body)
	}
	if !strings.Contains(body, "qwen3-32b-4bit") || !strings.Contains(body, "when it last answered") {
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

func TestHasTabFollowsTheKind(t *testing.T) {
	item := func(typ string, local bool) EngineItem {
		return EngineItem{Type: typ, Kind: engine.KindOf(typ), Local: local, Usable: true}
	}
	for _, c := range []struct {
		name string
		e    EngineItem
		tabs []string
	}{
		{"local oMLX", item(engine.TypeOMLX, true), []string{"overview", "models", "usage", "service", "config"}},
		{"remote oMLX", item(engine.TypeOMLX, false), []string{"overview", "models", "usage", "config"}},
		{"OpenAI-compatible", item(engine.TypeOpenAICompat, true), []string{"overview", "config"}},
		{"no adapter", EngineItem{Type: engine.TypeOMLX, Kind: engine.KindOf(engine.TypeOMLX), Local: true}, []string{"config"}},
	} {
		var got []string
		for _, tab := range []string{"overview", "models", "usage", "service", "config"} {
			if c.e.HasTab(tab) {
				got = append(got, tab)
			}
		}
		if strings.Join(got, ",") != strings.Join(c.tabs, ",") {
			t.Errorf("%s: tabs %v, want %v", c.name, got, c.tabs)
		}
	}
}

// imageEngine serves a fake mfluxible answering body on /health as engine 3.
func imageEngine(t *testing.T, body string) {
	t.Helper()
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	ec := engine.Config{ID: 3, Name: "mfluxible", Type: engine.TypeMfluxible, BaseURL: srv.URL + "/v1"}
	useEngines(t, []engine.Config{ec}, map[int]engine.Engine{3: engine.NewAdapter(ec, 2)})
}

func seedRender(t *testing.T, at time.Time, engineName string, status, ms int) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO request_logs(ts, method, path, client_ip, status_code, engine_name, duration_ms)
		VALUES (?,?,?,?,?,?,?)`, at.UTC().Format(time.RFC3339), "POST", "/v1/images/generations", "10.0.0.1", status, engineName, ms); err != nil {
		t.Fatal(err)
	}
}

func TestImageOverviewPage(t *testing.T) {
	imageEngine(t, strings.Replace(mfluxHealth, `"vlm":{"enabled":false,`, `"vlm":{"enabled":true,"backend":"mlx-vlm",`, 1))
	now := time.Now()
	y, m, d := now.Date()
	midnight := time.Date(y, m, d, 0, 0, 0, 0, time.Local)
	seedRender(t, now.Add(-time.Minute), "mfluxible", 200, 9000)
	seedRender(t, now.Add(-time.Minute), "mfluxible", 200, 10600)
	seedRender(t, now.Add(-time.Minute), "mfluxible", 500, 100)
	seedRender(t, midnight.Add(-time.Minute), "mfluxible", 200, 1000) // yesterday
	body := serveEngines(t, adminGet(t, "/admin/engines?engine=3")).Body.String()
	ov := between(body, `id="engine-overview"`, `id="ov-checks-h"`)
	for _, want := range []string{"Running · mfluxible 0.9.3", "FLUX.2-klein-4B", "4-bit", "4 steps by default", "Takes a mask.",
		"Vision", "On · mlx-vlm · no worker attached · model not loaded", "In use", "4.0 GB", "Cache", "300 MB", "Peak", "9.1 GB",
		"Renders today", "3 renders, 1 failed, 9.8 s on average"} {
		if !strings.Contains(ov, want) {
			t.Errorf("overview lacks %q", want)
		}
	}
	for _, gone := range []string{"tok/s", "Waiting", "Loaded models", "still loading"} {
		if strings.Contains(ov, gone) {
			t.Errorf("overview shows %q", gone)
		}
	}
}

func TestImageOverviewWithMissingNumbers(t *testing.T) {
	imageEngine(t, `{"status":"ok","version":"0.9.3","model_loaded":false,"available":["flux2-klein-4b"],
		"model":{"name":"flux2-klein-4b","label":"FLUX.2-klein-4B","quantize":null},
		"memory":{"active_bytes":null,"cache_bytes":null,"peak_bytes":null}}`)
	body := serveEngines(t, adminGet(t, "/admin/engines?engine=3")).Body.String()
	ov := between(body, `id="engine-overview"`, `id="ov-checks-h"`)
	if n := strings.Count(ov, "not available"); n != 3 {
		t.Errorf("%d figures not available, want 3:\n%s", n, ov)
	}
	// As the dashboard's figures: a dash in the figure's place, the words
	// small beside it, so they fit the tile.
	if n := strings.Count(ov, `<span class="ov-value">— <small>not available</small></span>`); n != 3 {
		t.Errorf("%d figures read as a dash, want 3:\n%s", n, ov)
	}
	for _, want := range []string{"The model is still loading. A first start downloads it.", "No renders today."} {
		if !strings.Contains(ov, want) {
			t.Errorf("overview lacks %q", want)
		}
	}
	for _, gone := range []string{"0 B", "-bit", "steps by default", "Takes", "Vision"} {
		if strings.Contains(ov, gone) {
			t.Errorf("overview shows %q:\n%s", gone, ov)
		}
	}
}
