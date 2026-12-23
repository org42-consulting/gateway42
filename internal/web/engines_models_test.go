package web

import (
	"context"
	"encoding/json"
	"gateway42/internal/engine"
	"gateway42/internal/omlx"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/mux"
)

// modelsOMLX is an oMLX server for the Models tab: a model list, a
// recorded call log, and a load handler that can hang or fail.
type modelsOMLX struct {
	srv       *httptest.Server
	mu        sync.Mutex
	calls     []string
	statusHit int
	loadHang  chan struct{} // when set, load waits on it
	loadFail  string        // when set, load answers 500 with this detail
	loadSeen  chan struct{} // closed on the first load call
	once      sync.Once
}

const modelsStatus = `{"final_ceiling":54000000000,"current_model_memory":27000000000,"load_seconds_per_gb_estimate":2.0,"models":[
	{"id":"zeta","loaded":false,"estimated_size":4000000000,"is_favorite":true,"model_alias":"chat"},
	{"id":"alpha","loaded":false,"estimated_size":2000000000},
	{"id":"mlx-community/Qwen3-8B-4bit","loaded":true,"estimated_size":18000000000,"pinned":true,"model_context_length":40960},
	{"id":"hidden-one","loaded":false,"is_hidden":true,"estimated_size":1000000000}]}`

func newModelsOMLX(t *testing.T) *modelsOMLX {
	m := &modelsOMLX{loadSeen: make(chan struct{})}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		m.mu.Lock()
		if r.URL.Path == "/api/status" {
			m.statusHit++
		}
		if r.URL.Path != "/v1/models/status" && r.URL.Path != "/health" && r.URL.Path != "/v1/models" &&
			!strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/admin/api/activity") && !strings.HasPrefix(r.URL.Path, "/admin/api/device") {
			m.calls = append(m.calls, strings.TrimSpace(r.Method+" "+r.URL.EscapedPath()+" "+string(b)))
		}
		hang, fail := m.loadHang, m.loadFail
		m.mu.Unlock()
		switch {
		case r.URL.Path == "/v1/models/status":
			w.Write([]byte(modelsStatus))
		case strings.HasSuffix(r.URL.Path, "/load"):
			m.once.Do(func() { close(m.loadSeen) })
			if hang != nil {
				<-hang
			}
			if fail != "" {
				w.WriteHeader(500)
				w.Write([]byte(`{"detail":"` + fail + `"}`))
				return
			}
			w.Write([]byte(`{}`))
		case r.URL.Path == "/api/status":
			w.Write([]byte(`{"version":"0.8.4"}`))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *modelsOMLX) log() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.calls...)
}

func withModelsEngine(t *testing.T, m *modelsOMLX) {
	t.Helper()
	ec := engine.Config{ID: 1, Name: "studio", Type: engine.TypeOMLX, BaseURL: m.srv.URL, APIKey: liveKey}
	useEngines(t, []engine.Config{ec}, map[int]engine.Engine{1: engine.NewAdapter(ec, 2)})
}

// oneServer is a single Server with its routes, so the overview cache and
// load tracker persist across the requests of one test.
func oneServer(t *testing.T) (*Server, *mux.Router) {
	t.Helper()
	ws := testServer()
	r := mux.NewRouter()
	ws.Routes(r)
	return ws, r
}

func serve(r http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func modelAction(t *testing.T, model, action string) *http.Request {
	t.Helper()
	return adminPost(t, "/admin/engines/1/models/action", url.Values{"model": {model}, "action": {action}})
}

func TestBuildModelsViewOrder(t *testing.T) {
	var ms omlx.ModelsStatus
	if err := json.Unmarshal([]byte(modelsStatus), &ms); err != nil {
		t.Fatal(err)
	}
	v := buildModelsView(1, ms, false, nil, time.Now())
	var ids []string
	for _, r := range v.Rows {
		ids = append(ids, r.ID)
	}
	if strings.Join(ids, ",") != "zeta,mlx-community/Qwen3-8B-4bit,alpha" || v.HiddenCount != 1 {
		t.Errorf("order = %v, hidden = %d", ids, v.HiddenCount)
	}
	v = buildModelsView(1, ms, true, nil, time.Now())
	if len(v.Rows) != 4 {
		t.Errorf("show hidden: %d rows", len(v.Rows))
	}
}

func TestEngineTabsNav(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withLiveEngines(t, newLiveOMLX(t))
	body := serveEngines(t, adminGet(t, "/admin/engines?engine=1")).Body.String()
	nav := between(body, `class="view-tabs"`, `</nav>`)
	for _, want := range []string{`href="/admin/engines/models?engine=1"`, `href="/admin/engines/usage?engine=1"`, `aria-current="page">Overview`} {
		if !strings.Contains(nav, want) {
			t.Errorf("tab nav lacks %q: %s", want, nav)
		}
	}
}

func TestModelsTabRenders(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withModelsEngine(t, newModelsOMLX(t))
	rec := serveEngines(t, adminGet(t, "/admin/engines/models?engine=1"))
	page := rec.Body.String()
	if rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	if !strings.Contains(page, `aria-current="page">Models`) || !strings.Contains(page, "Loading models") {
		t.Error("Models tab shell lacks its tab or the list placeholder")
	}
	// The list itself arrives as a fragment, so a slow oMLX never holds up the page.
	frag := serveEngines(t, adminGet(t, "/admin/engines/1/models"))
	body := frag.Body.String()
	for _, want := range []string{"zeta", "alpha", "mlx-community/Qwen3-8B-4bit", "Show hidden (1)", "27.0 GB / 54.0 GB", "2.0 s/GiB", "clients see: chat"} {
		if !strings.Contains(body, want) {
			t.Errorf("Models list lacks %q", want)
		}
	}
	if n := strings.Count(body, "clients see:"); n != 1 {
		t.Errorf("client name shown on %d rows, want only the aliased one", n)
	}
	if strings.Contains(body, "hidden-one") {
		t.Error("hidden model shown without Show hidden")
	}
	sidebar := between(page, `href="/admin/engines"`, `</a>`)
	if !strings.Contains(sidebar, `aria-current="page"`) {
		t.Errorf("sidebar Engines not active on the Models tab: %q", sidebar)
	}
}

func TestModelActionPosts(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	m := newModelsOMLX(t)
	withModelsEngine(t, m)
	ws, r := oneServer(t)
	a := ws.engines.OMLXEngine(1)
	ws.omlx.Get(context.Background(), 1, "studio", a)
	before := m.statusHit
	rec := serve(r, modelAction(t, "alpha", "pin"))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("pin: %d %s", rec.Code, rec.Body)
	}
	if got := m.log(); len(got) != 1 || got[0] != `PUT /admin/api/models/alpha/settings {"is_pinned":true}` {
		t.Errorf("oMLX calls = %q", got)
	}
	ws.omlx.Get(context.Background(), 1, "studio", a)
	if m.statusHit == before {
		t.Error("overview cache not invalidated after a model action")
	}
}

func TestModelActionBadInput(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	withModelsEngine(t, newModelsOMLX(t))
	_, r := oneServer(t)
	if rec := serve(r, modelAction(t, "alpha", "explode")); rec.Code != 400 {
		t.Errorf("unknown action: %d", rec.Code)
	}
	if rec := serve(r, modelAction(t, "", "pin")); rec.Code != 400 {
		t.Errorf("empty model: %d", rec.Code)
	}
	req := adminPost(t, "/admin/engines/9/models/action", url.Values{"model": {"a"}, "action": {"pin"}})
	if rec := serve(r, req); rec.Code != 404 {
		t.Errorf("non-oMLX engine: %d", rec.Code)
	}
}

func TestModelActionNeedsCSRFAndSession(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	withModelsEngine(t, newModelsOMLX(t))
	router := setupRouter()
	noToken := requestWithSession(t, http.MethodPost, "/admin/engines/1/models/action",
		map[interface{}]interface{}{"admin": true, csrfSessionKey: testCSRF})
	noToken.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	noToken.Body = io.NopCloser(strings.NewReader("model=alpha&action=pin"))
	if rec := serve(router, noToken); rec.Code != http.StatusForbidden {
		t.Errorf("no CSRF token: %d, want 403", rec.Code)
	}
	_, r := oneServer(t)
	anon := httptest.NewRequest(http.MethodPost, "/admin/engines/1/models/action", strings.NewReader("model=alpha&action=pin"))
	anon.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if rec := serve(r, anon); rec.Code != 401 {
		t.Errorf("no session: %d, want 401", rec.Code)
	}
}

func TestLoadReturns202WhileOMLXHangs(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	m := newModelsOMLX(t)
	m.loadHang = make(chan struct{})
	t.Cleanup(func() { close(m.loadHang) })
	withModelsEngine(t, m)
	_, r := oneServer(t)
	start := time.Now()
	rec := serve(r, modelAction(t, "alpha", "load"))
	if rec.Code != http.StatusAccepted || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("load: %d after %v", rec.Code, time.Since(start))
	}
}

func TestLoadTwiceOneCall(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	m := newModelsOMLX(t)
	m.loadHang = make(chan struct{})
	t.Cleanup(func() { close(m.loadHang) })
	withModelsEngine(t, m)
	_, r := oneServer(t)
	serve(r, modelAction(t, "alpha", "load"))
	<-m.loadSeen
	if rec := serve(r, modelAction(t, "alpha", "load")); rec.Code != http.StatusConflict {
		t.Errorf("second load: %d, want 409", rec.Code)
	}
	n := 0
	for _, c := range m.log() {
		if strings.HasSuffix(c, "/load") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("oMLX saw %d load calls, want 1", n)
	}
}

func TestLoadSurvivesRequestCancel(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	m := newModelsOMLX(t)
	m.loadHang = make(chan struct{})
	withModelsEngine(t, m)
	_, r := oneServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	req := modelAction(t, "alpha", "load").WithContext(ctx)
	serve(r, req)
	cancel()
	select {
	case <-m.loadSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("load never reached oMLX after the request was cancelled")
	}
	close(m.loadHang)
}

func TestFailedLoadShownOnRow(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	m := newModelsOMLX(t)
	m.loadFail = "out of memory"
	withModelsEngine(t, m)
	ws, r := oneServer(t)
	serve(r, modelAction(t, "alpha", "load"))
	var body string
	for range 50 {
		body = serve(r, adminGet(t, "/admin/engines/1/models")).Body.String()
		if strings.Contains(body, "Load failed") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(body, "Load failed: out of memory") {
		t.Fatalf("failed load not on the row: %s", body)
	}
	if rec := serve(r, modelAction(t, "alpha", "dismiss")); rec.Code != 200 {
		t.Fatalf("dismiss: %d", rec.Code)
	}
	if strings.Contains(serve(r, adminGet(t, "/admin/engines/1/models")).Body.String(), "Load failed") {
		t.Error("dismissed load error still shown")
	}
	_ = ws
}

func TestModelIDWithSlashRoundTrips(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	m := newModelsOMLX(t)
	withModelsEngine(t, m)
	_, r := oneServer(t)
	frag := serve(r, adminGet(t, "/admin/engines/1/models")).Body.String()
	if !strings.Contains(frag, `data-model="mlx-community/Qwen3-8B-4bit"`) {
		t.Errorf("fragment lacks the slashed id as data-model")
	}
	serve(r, modelAction(t, "mlx-community/Qwen3-8B-4bit", "unload"))
	if got := m.log(); len(got) != 1 || got[0] != "POST /v1/models/mlx-community%2FQwen3-8B-4bit/unload" {
		t.Errorf("oMLX calls = %q", got)
	}
}

func TestModelsTabHasHFSearch(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withModelsEngine(t, newModelsOMLX(t))
	body := serveEngines(t, adminGet(t, "/admin/engines/models?engine=1")).Body.String()
	for _, want := range []string{`id="search-model-name"`, `src="/static/js/hf-download.js"`, `id="pull-engine"`, `value="1"`, "Hugging Face"} {
		if !strings.Contains(body, want) {
			t.Errorf("Models tab lacks %q", want)
		}
	}
}

// A load the gateway has started counts as loading from the moment it is
// accepted, before oMLX reports is_loading, so the list keeps polling until
// the load ends and its error (if any) shows.
func TestInflightLoadShowsLoading(t *testing.T) {
	lt := newLoadTracker()
	release := make(chan struct{})
	defer close(release)
	if !lt.Start(1, "b", func(context.Context) error { <-release; return nil }) {
		t.Fatal("load not started")
	}
	ms := omlx.ModelsStatus{Models: []omlx.ModelStatus{{ID: "a"}, {ID: "b"}, {ID: "c", Loaded: true}}}
	v := buildModelsView(1, ms, false, nil, time.Now())
	markInflight(&v, lt.Inflight(1))
	got := map[string]bool{}
	for _, r := range v.Rows {
		got[r.ID] = r.Loading
	}
	if !v.AnyLoading || !got["b"] || got["a"] || got["c"] {
		t.Errorf("AnyLoading %v, loading %v; want only b", v.AnyLoading, got)
	}
	if len(lt.Inflight(2)) != 0 {
		t.Error("engine 2 sees engine 1's load")
	}
}

// The Settings page links oMLX engines to the Models tab instead of listing
// their models, so it has no reason to ask oMLX which are loaded — and the
// probe no longer asks either: its oMLX overlay runs only on a background
// warm-up. Here the warm-up is what the page counts on.
func TestSettingsPageSkipsOMLXStatus(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	var mu sync.Mutex
	statusReads := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models/status":
			mu.Lock()
			statusReads++
			mu.Unlock()
			w.Write([]byte(`{"models":[{"id":"m","loaded":true}]}`))
		case "/v1/models":
			w.Write([]byte(`{"object":"list","data":[{"id":"m","object":"model"}]}`))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	ec := engine.Config{ID: 1, Name: "studio", Type: engine.TypeOMLX, BaseURL: srv.URL, APIKey: liveKey}
	reg := useEngines(t, []engine.Config{ec}, map[int]engine.Engine{1: engine.NewAdapter(ec, 2)})
	reg.WarmProbes(t.Context())
	rec := serveEngines(t, adminGet(t, "/admin/engines/add"))
	mu.Lock()
	defer mu.Unlock()
	if rec.Code != 200 || statusReads != 1 {
		t.Errorf("engine list: %d, /v1/models/status read %d times, want 1 (the probe's overlay)", rec.Code, statusReads)
	}
}

// No tab page but Overview waits on oMLX: a hung engine still gets the page shell at
// once, and the data follows from the fragment routes.
func TestTabsDontWaitForOMLX(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	ec := engine.Config{ID: 1, Name: "studio", Type: engine.TypeOMLX, BaseURL: srv.URL, APIKey: liveKey}
	useEngines(t, []engine.Config{ec}, map[int]engine.Engine{1: engine.NewAdapter(ec, 2)})
	for path, want := range map[string]string{"/admin/engines/models?engine=1": "Loading models", "/admin/engines/usage?engine=1": "Loading usage", "/admin/engines/config?engine=1": "Loading settings"} {
		start := time.Now()
		rec := serveEngines(t, adminGet(t, path))
		if d := time.Since(start); d > time.Second || rec.Code != 200 || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: %d in %v, has %q: %v", path, rec.Code, d, want, strings.Contains(rec.Body.String(), want))
		}
	}
}

// TestModelsTabCards: the model list and the Hugging Face download are cards
// of their own, each with a card title, and the tab has no outer card.
func TestModelsTabCards(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withModelsEngine(t, newModelsOMLX(t))
	body := serveEngines(t, adminGet(t, "/admin/engines/models?engine=1")).Body.String()
	list := between(body, `<section class="card" aria-labelledby="models-list-h">`, `</section>`)
	if !strings.Contains(list, `<h2 id="models-list-h">Models on this server</h2>`) || !strings.Contains(list, `id="models-list"`) {
		t.Errorf("model list card: %q", list)
	}
	dl := between(body, `<section class="card hf-section" aria-labelledby="hf-h">`, `</section>`)
	if !strings.Contains(dl, `<h2 id="hf-h">Download a new model</h2>`) || !strings.Contains(dl, `id="search-model-name"`) || !strings.Contains(dl, `id="pull-status"`) {
		t.Errorf("download card: %q", dl)
	}
	if strings.Contains(body, "<label>Download new model</label>") {
		t.Error("the old label is still the download section's title")
	}
	if i := strings.Index(body, "engine-overview-card"); i >= 0 && i < strings.Index(body, `id="models"`) {
		t.Error("the Models tab is still wrapped in one card")
	}
}

// TestModelRowButtonsHaveIcons: Load, Unload and Settings are icon-only
// buttons. The icon is decoration; the button's accessible name says what it
// does to which model, and its tooltip says the same to a mouse.
func TestModelRowButtonsHaveIcons(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withModelsEngine(t, newModelsOMLX(t))
	frag := serveEngines(t, adminGet(t, "/admin/engines/1/models")).Body.String()
	for _, c := range []struct{ act, name string }{
		{"preload", "Load alpha"},
		{"unload", "Unload mlx-community/Qwen3-8B-4bit"},
		{"settings", "Settings for alpha"},
	} {
		var btn []string
		for _, m := range regexp.MustCompile(`(?s)(<button[^>]*data-act="`+c.act+`"[^>]*>)(.*?)</button>`).FindAllStringSubmatch(frag, -1) {
			if strings.Contains(m[1], `aria-label="`+c.name+`"`) {
				btn = m
			}
		}
		if btn == nil {
			t.Errorf("no %s button named %q", c.act, c.name)
			continue
		}
		// The dashboard's icon-only row action style (.btn-icon), not one of its own.
		class := regexp.MustCompile(`class="([^"]*)"`).FindStringSubmatch(btn[1])
		if !strings.Contains(btn[1], `title="`) || class == nil || !slices.Contains(strings.Fields(class[1]), "btn-icon") {
			t.Errorf("%s button lacks a tooltip or the shared icon-button style: %s", c.act, btn[1])
		}
		if !strings.Contains(btn[2], "<svg") || !strings.Contains(btn[2], `aria-hidden="true"`) || strings.Contains(btn[2], "<span>") {
			t.Errorf("%s button content: %q", c.act, btn[2])
		}
	}
}

// What the Load button asks: the gateway words it, the page only shows it.
func TestLoadPreviewText(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withModelsEngine(t, newModelsOMLX(t))
	body := serveEngines(t, adminGet(t, "/admin/engines/1/models")).Body.String()
	row := between(body, `data-model="zeta"`, `>`)
	if want := `data-load-text="Needs about 4.0 GB; 27.0 GB is free. Loading takes about 7 s."`; !strings.Contains(row, want) {
		t.Errorf("zeta's row lacks %s: %s", want, row)
	}
	if strings.Contains(row, "data-load-warn") {
		t.Errorf("a warning on a model that fits: %s", row)
	}
	if row := between(body, `data-model="mlx-community/Qwen3-8B-4bit"`, `>`); strings.Contains(row, "data-load") {
		t.Errorf("a load question on a loaded model: %s", row)
	}
}

// The list does not say from where on oMLX makes room; its activity does.
func TestLoadPreviewKnowsTheSoftLimit(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withLiveEngines(t, omlxAnswers(t, map[string]string{
		"/health":             `{"status":"healthy"}`,
		"/api/status":         `{"version":"0.8.6"}`,
		"/v1/models":          `{"data":[]}`,
		"/admin/api/activity": `{"active_models":{"models":[],"memory_pressure":{"enabled":true,"soft_bytes":45900000000,"hard_bytes":51300000000,"pressure_level":"ok"}}}`,
		"/v1/models/status": `{"final_ceiling":54000000000,"current_model_memory":40000000000,"models":[
			{"id":"new","estimated_size":10000000000},{"id":"old","loaded":true,"actual_size":40000000000,"last_access":5}]}`,
	}))
	row := between(serveEngines(t, adminGet(t, "/admin/engines/1/models")).Body.String(), `data-model="new"`, ">")
	if !strings.Contains(row, "Needs about 10.0 GB; 14.0 GB is free.") || !strings.Contains(row, "will probably unload old (40.0 GB) first") {
		t.Errorf("row = %s", row)
	}
}

func TestLoadWords(t *testing.T) {
	old, older := omlx.Victim{ID: "old-one", Bytes: 18e9}, omlx.Victim{ID: "older", Bytes: 4e9}
	for name, c := range map[string]struct {
		fit        omlx.Fit
		text, warn string
	}{
		"all known":    {omlx.Fit{Need: 4e9, Free: 27e9, Seconds: 7.4, Enough: true}, "Needs about 4.0 GB; 27.0 GB is free. Loading takes about 7 s.", ""},
		"no speed yet": {omlx.Fit{Need: 4e9, Free: 27e9, Enough: true}, "Needs about 4.0 GB; 27.0 GB is free.", ""},
		"no ceiling":   {omlx.Fit{Need: 4e9, Free: -1, Seconds: 7.4, Enough: true}, "Needs about 4.0 GB. Loading takes about 7 s.", ""},
		"no size":      {omlx.Fit{Free: 27e9, Enough: true}, "27.0 GB is free.", ""},
		"nothing":      {omlx.Fit{Free: -1, Enough: true}, "oMLX does not say how much memory this needs.", ""},
		"one goes": {omlx.Fit{Need: 4e9, Free: 0, Seconds: 150, Enough: true, Evict: []omlx.Victim{old}}, "Needs about 4.0 GB; nothing is free. Loading takes about 3 min.",
			"It does not fit beside what is loaded. oMLX will probably unload old-one (18.0 GB) first: it was used longest ago."},
		"two go": {omlx.Fit{Need: 4e9, Free: 1e9, Enough: true, Evict: []omlx.Victim{older, old}}, "Needs about 4.0 GB; 1.0 GB is free.",
			"It does not fit beside what is loaded. oMLX will probably unload older (4.0 GB) and old-one (18.0 GB) first: they were used longest ago."},
		"fits, yet one goes": {omlx.Fit{Need: 4e9, Free: 9e9, Enough: true, Evict: []omlx.Victim{old}}, "Needs about 4.0 GB; 9.0 GB is free.",
			"It fits, but close to oMLX's memory limit. oMLX will probably unload old-one (18.0 GB) first: it was used longest ago."},
		"refused": {omlx.Fit{Need: 4e9, Free: 1e9}, "Needs about 4.0 GB; 1.0 GB is free.",
			"It does not fit, even with every model that is not pinned unloaded. oMLX will probably refuse it."},
	} {
		if text, warn := loadText(c.fit), loadWarn(c.fit); text != c.text || warn != c.warn {
			t.Errorf("%s:\n got %q / %q\nwant %q / %q", name, text, warn, c.text, c.warn)
		}
	}
}
