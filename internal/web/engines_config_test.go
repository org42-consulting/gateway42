package web

import (
	"encoding/json"
	"fmt"
	"gateway42/internal/engine"
	"gateway42/internal/omlx"
	"gateway42/internal/store"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// configSettings is a trimmed GET /admin/api/global-settings answer: plain
// settings, one that needs a restart, a risky one, a secret outside auth, a
// choice, a number with a unit, a model, and the auth and system sections that
// must never show.
const configSettings = `{
 "server": {"host": "127.0.0.1", "port": 8000, "log_level": "info"},
 "sampling": {"temperature": 0.6, "max_tokens": 32768},
 "cache": {"enabled": true, "ssd_cache_dir": "/Volumes/ssd/cache"},
 "memory": {"memory_guard_tier": "balanced"},
 "claude_code": {"opus_model": null},
 "mcp": {"config_path": "/Users/u/mcp.json"},
 "integrations": {"web_search_brave_api_key": "brave-secret-1", "splash_max_memory_gb": null},
 "auth": {"api_key": "main-secret", "sub_keys": [{"key": "omlx-0123456789abcdef0123456789abcdef", "name": "ci", "created_at": "2026-11-30"}]},
 "system": {"total_memory": 1}
}`

// configOMLX serves global settings and records every write to the config
// and sub-key routes.
type configOMLX struct {
	srv      *httptest.Server
	mu       sync.Mutex
	settings string
	models   string // GET /v1/models/status; empty answers like any other GET
	stats    string // GET /admin/api/stats; empty answers like any other GET
	// POST /admin/api/ssd-cache/clear answers clearStatus (0: 200) with
	// clearBody (empty: three files deleted).
	clearStatus int
	clearBody   string
	writes      []string
	reads       int  // GETs of global-settings
	fail        bool // answer every request with 500
}

func newConfigOMLX(t *testing.T) *configOMLX {
	c := &configOMLX{settings: configSettings}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.fail {
			w.WriteHeader(http.StatusInternalServerError)
			w.Write([]byte(`{"detail":"settings store unavailable"}`))
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/admin/api/global-settings" {
			c.reads++
			w.Write([]byte(c.settings))
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models/status" && c.models != "" {
			w.Write([]byte(c.models))
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/admin/api/stats" && c.stats != "" {
			w.Write([]byte(c.stats))
			return
		}
		if r.Method != http.MethodGet {
			c.writes = append(c.writes, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(b)))
		}
		if r.Method == http.MethodPost && r.URL.Path == "/admin/api/ssd-cache/clear" {
			if c.clearStatus != 0 {
				w.WriteHeader(c.clearStatus)
			}
			if c.clearBody == "" {
				w.Write([]byte(`{"status":"ok","total_deleted":3,"distributed_ranks":0}`))
			} else {
				w.Write([]byte(c.clearBody))
			}
			return
		}
		w.Write([]byte(`{"success":true,"message":""}`))
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *configOMLX) written() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.writes...)
}

func withConfigEngine(t *testing.T, c *configOMLX) {
	t.Helper()
	ec := engine.Config{ID: 1, Name: "studio", Type: engine.TypeOMLX, BaseURL: c.srv.URL, APIKey: liveKey}
	useEngines(t, []engine.Config{ec}, map[int]engine.Engine{1: engine.NewAdapter(ec, 2)})
}

func configSetup(t *testing.T) (*configOMLX, http.Handler) {
	t.Helper()
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	c := newConfigOMLX(t)
	withConfigEngine(t, c)
	_, r := oneServer(t)
	return c, r
}

func saveConfig(t *testing.T, changes string) *http.Request {
	return adminPost(t, "/admin/engines/1/config", url.Values{"changes": {changes}})
}

func snapshotCount(t *testing.T) int {
	t.Helper()
	l, err := st.ListConfigSnapshots(1)
	if err != nil {
		t.Fatal(err)
	}
	return len(l)
}

func TestConfigTabShell(t *testing.T) {
	_, r := configSetup(t)
	rec := serve(r, adminGet(t, "/admin/engines/config?engine=1"))
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, `aria-current="page">Settings</a>`) || !strings.Contains(body, "Loading settings") {
		t.Errorf("config shell: %d", rec.Code)
	}
	if strings.Contains(body, "main-secret") {
		t.Error("shell carries a secret")
	}
}

func TestConfigBodyGroupsAndFlags(t *testing.T) {
	_, r := configSetup(t)
	rec := serve(r, adminGet(t, "/admin/engines/1/config"))
	body := rec.Body.String()
	if rec.Code != 200 {
		t.Fatalf("config body: %d", rec.Code)
	}
	for _, want := range []string{">Server<", ">Generation defaults<", `data-path="sampling.temperature"`, `data-path="server.port"`,
		"locks out", `<span class="os-tag">Restart</span>`, `data-path="integrations.web_search_brave_api_key"`, `type="password"`} {
		if !strings.Contains(body, want) {
			t.Errorf("config body lacks %q", want)
		}
	}
	for _, gone := range []string{"main-secret", "brave-secret-1", "auth.", "system.", "0123456789abcdef0123456789abcdef"} {
		if strings.Contains(body, gone) {
			t.Errorf("config body shows %q", gone)
		}
	}
}

func TestConfigSaveSendsPostFields(t *testing.T) {
	c, r := configSetup(t)
	rec := serve(r, saveConfig(t, `{"sampling.temperature":"0.7","cache.enabled":true}`))
	if rec.Code != 200 {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	w := c.written()
	if len(w) != 1 || !strings.HasPrefix(w[0], "POST /admin/api/global-settings ") {
		t.Fatalf("writes %q", w)
	}
	var sent map[string]any
	json.Unmarshal([]byte(strings.TrimPrefix(w[0], "POST /admin/api/global-settings ")), &sent)
	if len(sent) != 1 || sent["sampling_temperature"] != 0.7 {
		t.Errorf("sent %v (cache.enabled was already true)", sent)
	}
	if n := snapshotCount(t); n != 1 {
		t.Errorf("snapshots after save = %d, want 1 (taken before saving)", n)
	}
}

func TestConfigSaveNamesRestart(t *testing.T) {
	_, r := configSetup(t)
	rec := serve(r, saveConfig(t, `{"server.port":"8001"}`))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Saved 1 setting · Port takes effect after a restart") {
		t.Errorf("save port: %d %s", rec.Code, rec.Body)
	}
}

func TestConfigSaveSecretOnlyWhenTyped(t *testing.T) {
	c, r := configSetup(t)
	serve(r, saveConfig(t, `{"integrations.web_search_brave_api_key":""}`))
	if w := c.written(); len(w) != 0 {
		t.Errorf("empty secret box sent %q", w)
	}
	serve(r, saveConfig(t, `{"integrations.web_search_brave_api_key":"brave-new"}`))
	if w := c.written(); len(w) != 1 || !strings.Contains(w[0], `"web_search_brave_api_key":"brave-new"`) {
		t.Errorf("typed secret: writes %q", w)
	}
}

func TestConfigSaveRejects(t *testing.T) {
	c, r := configSetup(t)
	for _, ch := range []string{`{"nope.nope":"1"}`, `{"auth.api_key":"x"}`, `{"sampling.max_tokens":"lots"}`, `{"server.log_level":"loud"}`, `not json`} {
		if rec := serve(r, saveConfig(t, ch)); rec.Code != 400 {
			t.Errorf("%s: %d, want 400", ch, rec.Code)
		}
	}
	if w := c.written(); len(w) != 0 || snapshotCount(t) != 0 {
		t.Errorf("rejected changes wrote %q / snapshots %d", w, snapshotCount(t))
	}
}

func TestConfigSaveUnchanged(t *testing.T) {
	c, r := configSetup(t)
	rec := serve(r, saveConfig(t, `{"sampling.temperature":"0.6","server.log_level":"info"}`))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Nothing changed") || len(c.written()) != 0 || snapshotCount(t) != 0 {
		t.Errorf("unchanged: %d %s writes %q", rec.Code, rec.Body, c.written())
	}
}

func TestSnapshotHasNoSecrets(t *testing.T) {
	_, r := configSetup(t)
	if rec := serve(r, adminPost(t, "/admin/engines/1/config/snapshots", url.Values{"label": {"pre-upgrade"}})); rec.Code != 200 {
		t.Fatalf("snapshot: %d %s", rec.Code, rec.Body)
	}
	l, _ := st.ListConfigSnapshots(1)
	if len(l) != 1 || l[0].Label != "pre-upgrade" || l[0].Kind != "manual" {
		t.Fatalf("snapshots %+v", l)
	}
	s, _ := st.GetConfigSnapshot(l[0].ID)
	for _, gone := range []string{"main-secret", "brave-secret-1", "auth.", "system.", "omlx-0123"} {
		if strings.Contains(s.Settings, gone) {
			t.Errorf("snapshot holds %q: %s", gone, s.Settings)
		}
	}
	if !strings.Contains(s.Settings, `"sampling.temperature":0.6`) {
		t.Errorf("snapshot lacks settings: %s", s.Settings)
	}
}

func TestConfigRestoreDiffAndApply(t *testing.T) {
	c, r := configSetup(t)
	serve(r, adminPost(t, "/admin/engines/1/config/snapshots", url.Values{"label": {"before"}}))
	l, _ := st.ListConfigSnapshots(1)
	sid := l[0].ID
	c.mu.Lock()
	c.settings = strings.Replace(strings.Replace(configSettings, `"temperature": 0.6`, `"temperature": 0.9`, 1), `"port": 8000`, `"port": 8001`, 1)
	c.mu.Unlock()

	diff := serve(r, adminGet(t, fmt.Sprintf("/admin/engines/1/config/snapshots/%d/diff", sid))).Body.String()
	if !strings.Contains(diff, "sampling.temperature") || !strings.Contains(diff, "server.port") || !strings.Contains(diff, "change it deliberately") {
		t.Errorf("diff lacks the apply row or the skipped port: %s", diff)
	}
	rec := serve(r, adminPost(t, fmt.Sprintf("/admin/engines/1/config/snapshots/%d/restore", sid), nil))
	if rec.Code != 200 {
		t.Fatalf("restore: %d %s", rec.Code, rec.Body)
	}
	w := c.written()
	if len(w) != 1 || !strings.Contains(w[0], `"sampling_temperature":0.6`) || strings.Contains(w[0], "port") {
		t.Errorf("restore wrote %q", w)
	}
	if n := snapshotCount(t); n != 2 {
		t.Errorf("snapshots = %d, want 2 (the manual one and one before restoring)", n)
	}
}

func TestConfigSnapshotOtherEngine404(t *testing.T) {
	_, r := configSetup(t)
	id, _ := st.SaveConfigSnapshot(storeSnapshot(2, "studio")) // another engine, once called studio too
	if rec := serve(r, adminGet(t, fmt.Sprintf("/admin/engines/1/config/snapshots/%d/diff", id))); rec.Code != 404 {
		t.Errorf("another engine's snapshot: %d, want 404", rec.Code)
	}
}

func TestConfigReloadAndClear(t *testing.T) {
	c, r := configSetup(t)
	for _, p := range []string{"reload", "clear-stats"} {
		if rec := serve(r, adminPost(t, "/admin/engines/1/config/"+p, nil)); rec.Code != 200 {
			t.Errorf("%s: %d %s", p, rec.Code, rec.Body)
		}
	}
	w := c.written()
	if len(w) != 2 || !strings.HasPrefix(w[0], "POST /admin/api/reload") || !strings.HasPrefix(w[1], "POST /admin/api/stats/clear") {
		t.Errorf("writes %q", w)
	}
}

func TestConfigNeedsCSRF(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	withConfigEngine(t, newConfigOMLX(t))
	router := setupRouter()
	for _, p := range []string{"/admin/engines/1/config", "/admin/engines/1/config/snapshots", "/admin/engines/1/config/reload", "/admin/engines/1/config/clear-stats", "/admin/engines/1/config/clear-ssd-cache"} {
		req := requestWithSession(t, http.MethodPost, p, map[interface{}]interface{}{"admin": true, csrfSessionKey: testCSRF})
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Body = io.NopCloser(strings.NewReader(`changes={}`))
		if rec := serve(router, req); rec.Code != http.StatusForbidden {
			t.Errorf("%s without token: %d, want 403", p, rec.Code)
		}
	}
}

func storeSnapshot(engineID int, engineName string) store.ConfigSnapshot {
	return store.ConfigSnapshot{EngineID: engineID, EngineName: engineName, Kind: "manual", TakenAt: time.Now(), Settings: "{}"}
}

// TestConfigLoadReadsSettingsOnce: the settings and the sub-key list come
// from the same global-settings answer.
func TestConfigLoadReadsSettingsOnce(t *testing.T) {
	c, r := configSetup(t)
	serve(r, adminGet(t, "/admin/engines/1/config"))
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reads != 1 {
		t.Errorf("global-settings read %d times, want 1", c.reads)
	}
}

// TestConfigCards: settings, sub-keys, snapshots and maintenance are cards of
// their own, each with its message line, also when oMLX cannot answer, and the
// page puts no card around them.
func TestConfigCards(t *testing.T) {
	c, r := configSetup(t)
	shell := serve(r, adminGet(t, "/admin/engines/config?engine=1")).Body.String()
	if strings.Contains(shell, "engine-overview-card") {
		t.Error("the Settings tab is wrapped in a card")
	}
	for _, fail := range []bool{false, true} {
		c.mu.Lock()
		c.fail = fail
		c.mu.Unlock()
		body := serve(r, adminGet(t, "/admin/engines/1/config")).Body.String()
		cards := strings.Split(body, `class="card`)[1:]
		titles := []string{"oMLX settings", "Sub-keys", "Snapshots", "Maintenance"}
		if len(cards) != len(titles) {
			t.Fatalf("oMLX failing %v: %d cards, want %d", fail, len(cards), len(titles))
		}
		for i, title := range titles {
			if !strings.Contains(cards[i], ">"+title+"</h2>") {
				t.Errorf("oMLX failing %v: card %d is not %s", fail, i+1, title)
			}
			// The SSD cache row has a line of its own besides the card's.
			if strings.Count(cards[i], "cfg-flash")-strings.Count(cards[i], "cfg-flash os-ssd-flash") != 1 {
				t.Errorf("oMLX failing %v: the %s card needs one message line of its own", fail, title)
			}
		}
	}
}

// TestConfigSubKeysUnavailable: when oMLX cannot answer, the sub-key section
// says so instead of claiming there are none.
func TestConfigSubKeysUnavailable(t *testing.T) {
	c, r := configSetup(t)
	c.mu.Lock()
	c.fail = true
	c.mu.Unlock()
	body := serve(r, adminGet(t, "/admin/engines/1/config")).Body.String()
	sk := between(body, `cfg-subkeys"`, `</section>`)
	if strings.Contains(sk, "No sub-keys") || !strings.Contains(sk, "unavailable") {
		t.Errorf("sub-keys section on a failed read: %s", sk)
	}
}

// TestConfigEmptySecretIsPassword: an unset secret is still a password box
// (a key typed into it must not show in clear) and says it is not set.
func TestConfigEmptySecretIsPassword(t *testing.T) {
	c, r := configSetup(t)
	c.mu.Lock()
	c.settings = strings.Replace(c.settings, `"brave-secret-1"`, `""`, 1)
	c.mu.Unlock()
	body := serve(r, adminGet(t, "/admin/engines/1/config")).Body.String()
	f := rowOf(body, "integrations.web_search_brave_api_key")
	if !strings.Contains(f, `type="password"`) || !strings.Contains(f, "not set") || strings.Contains(f, "•••• set") {
		t.Errorf("empty secret field: %s", f)
	}
}

// TestSnapshotLabelCutAtCharacters: a long label is cut to 80 characters,
// never through the middle of one.
func TestSnapshotLabelCutAtCharacters(t *testing.T) {
	_, r := configSetup(t)
	serve(r, adminPost(t, "/admin/engines/1/config/snapshots", url.Values{"label": {strings.Repeat("é", 100)}}))
	l, _ := st.ListConfigSnapshots(1)
	if len(l) != 1 || !utf8.ValidString(l[0].Label) || utf8.RuneCountInString(l[0].Label) != 80 {
		t.Errorf("label %q", l)
	}
}

// ssdStats is oMLX's runtime cache figure: 22.6 GB in 3 files of 200 GB.
const ssdStats = `{"runtime_cache": {"total_size_bytes": 22600000000, "total_num_files": 3, "disk_max_bytes": 200000000000,
 "ssd_cache_unavailable": false, "ssd_cache_dir": "/Volumes/ssd/cache"}}`

func TestSSDRowText(t *testing.T) {
	for _, c := range []struct {
		u             omlx.CacheUsage
		ok            bool
		text, confirm string
	}{
		{omlx.CacheUsage{SizeBytes: 22.6e9, Files: 3, MaxBytes: 200e9}, true, "22.6 GB of 200.0 GB · 3 files", "Delete 22.6 GB?"},
		{omlx.CacheUsage{SizeBytes: 22.6e9, Files: 1}, true, "22.6 GB · 1 file", "Delete 22.6 GB?"},
		{omlx.CacheUsage{MaxBytes: 200e9}, true, "Empty", "Really delete?"},
		{omlx.CacheUsage{}, false, "Size unknown", "Really delete?"},
	} {
		if r := ssdRow(c.u, c.ok); r.Text != c.text || r.Confirm != c.confirm || r.Unavailable {
			t.Errorf("%+v %v: %+v, want %q %q", c.u, c.ok, r, c.text, c.confirm)
		}
	}
	if r := ssdRow(omlx.CacheUsage{Unavailable: true}, true); !r.Unavailable {
		t.Error("an unavailable folder is not said")
	}
}

func ssdBody(t *testing.T, stats string) string {
	t.Helper()
	c, r := configSetup(t)
	c.mu.Lock()
	c.stats = stats
	c.mu.Unlock()
	return serve(r, adminGet(t, "/admin/engines/1/config")).Body.String()
}

func TestSSDCacheRowInCacheSection(t *testing.T) {
	cache := between(ssdBody(t, ssdStats), `data-section="cache"`, `</details>`)
	for _, want := range []string{"SSD cache in use", `<span class="os-ssd-usage">22.6 GB of 200.0 GB · 3 files</span>`,
		`data-cact="clear-ssd-cache" data-confirm="Delete 22.6 GB?"`, ">Delete SSD cache</button>", `data-find="ssd cache in use`} {
		if !strings.Contains(cache, want) {
			t.Errorf("Cache section lacks %q", want)
		}
	}
	if !strings.Contains(between(ssdBody(t, ssdStats), `id="os-cache"`, `</summary>`), ">2 settings<") {
		t.Error("the SSD cache row is counted as a setting")
	}
}

func TestSSDCacheRowUnavailable(t *testing.T) {
	cache := between(ssdBody(t, strings.Replace(ssdStats, `"ssd_cache_unavailable": false`, `"ssd_cache_unavailable": true`, 1)), `data-section="cache"`, `</details>`)
	if !strings.Contains(cache, "The SSD cache folder is not available.") || strings.Contains(cache, `data-cact="clear-ssd-cache"`) {
		t.Errorf("unavailable folder: %s", cache)
	}
}

func TestSSDCacheRowUnknown(t *testing.T) {
	cache := between(ssdBody(t, ""), `data-section="cache"`, `</details>`)
	if !strings.Contains(cache, `<span class="os-ssd-usage">Size unknown</span>`) || !strings.Contains(cache, `data-confirm="Really delete?"`) {
		t.Errorf("unknown size: %s", cache)
	}
}

func TestClearSSDCache(t *testing.T) {
	c, r := configSetup(t)
	c.mu.Lock()
	c.stats = ssdStats
	c.mu.Unlock()
	rec := serve(r, adminPost(t, "/admin/engines/1/config/clear-ssd-cache", nil))
	var res struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
		Usage   string `json:"usage"`
	}
	json.Unmarshal(rec.Body.Bytes(), &res)
	if rec.Code != 200 || !res.OK || res.Message != "Deleted 3 SSD cache files" || res.Usage != "22.6 GB of 200.0 GB · 3 files" {
		t.Errorf("delete: %d %s", rec.Code, rec.Body)
	}
	if w := c.written(); len(w) != 1 || !strings.HasPrefix(w[0], "POST /admin/api/ssd-cache/clear") {
		t.Errorf("writes %q", w)
	}
}

func TestClearSSDCacheBusy(t *testing.T) {
	c, r := configSetup(t)
	c.mu.Lock()
	c.clearStatus = http.StatusConflict
	c.clearBody = `{"detail":"Splash model is busy; try again when it is idle"}`
	c.mu.Unlock()
	rec := serve(r, adminPost(t, "/admin/engines/1/config/clear-ssd-cache", nil))
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "busy") || strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Errorf("busy: %d %s", rec.Code, rec.Body)
	}
}

func TestSSDCacheScriptKeepsEdits(t *testing.T) {
	b, err := os.ReadFile("../../templates/engines.html")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	i := strings.Index(js, "case 'clear-ssd-cache'")
	if i < 0 {
		t.Fatal("no clear-ssd-cache action in the script")
	}
	act := js[i+1:]
	act = act[:strings.Index(act, "case '")]
	for _, want := range []string{"armed(", "/clear-ssd-cache", ".os-ssd-usage"} {
		if !strings.Contains(act, want) {
			t.Errorf("the action lacks %q", want)
		}
	}
	if strings.Contains(act, "load(") {
		t.Error("deleting the SSD cache reloads the card and throws away unsaved edits")
	}
}

// A section link in the left menu lands even when its section was not on the
// tab yet (the first load had failed or not finished: the next load goes
// there) or the find box hid it (the box is emptied). A link to a section the
// tab does not have is hidden.
func TestSectionLinksAlwaysLand(t *testing.T) {
	js := settingsScript(t)
	if strings.Contains(js, ".then(openFromHash)") {
		t.Error("the page's #os- address is looked at once, even after a failed load")
	}
	nav := between(js, "// The left menu's section links", "\n    });")
	if !strings.Contains(nav, "asked = a.dataset.osOpen") || !strings.Contains(nav, "reveal(d)") {
		t.Errorf("a link to a section not on the tab yet is dropped: %s", nav)
	}
	rv := between(js, "function reveal(d) {", "\n    }")
	for _, want := range []string{"if (d.hidden)", ".value = ''", "find('')", "d.open = true"} {
		if !strings.Contains(rv, want) {
			t.Errorf("reveal lacks %q: a section the find box hides stays hidden", want)
		}
	}
	ld := between(js, "async function load(", "} catch (e) {")
	for _, want := range []string{"goAsked()", "links()"} {
		if !strings.Contains(ld, want) {
			t.Errorf("a load does not call %s", want)
		}
	}
	if l := between(js, "function links() {", "\n    }"); !strings.Contains(l, "a.hidden = !document.getElementById('os-' + a.dataset.osOpen)") {
		t.Errorf("links to sections the tab lacks stay: %q", l)
	}
}

// The settings, the model list and the SSD cache size are three reads of
// oMLX. The tab asks for them at once, so it waits for the slowest instead of
// all three in a row: here the settings answer only after both other reads
// have arrived, and give up after two seconds.
func TestConfigReadsOMLXAtOnce(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	var mu sync.Mutex
	seen := map[string]bool{}
	both := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/admin/api/global-settings":
			select {
			case <-both:
				w.Write([]byte(configSettings))
			case <-time.After(2 * time.Second):
				w.WriteHeader(http.StatusGatewayTimeout)
				w.Write([]byte(`{"detail":"asked for the settings alone"}`))
			}
		case "/v1/models/status", "/admin/api/stats":
			mu.Lock()
			if !seen[r.URL.Path] {
				seen[r.URL.Path] = true
				if len(seen) == 2 {
					close(both)
				}
			}
			mu.Unlock()
			if r.URL.Path == "/admin/api/stats" {
				w.Write([]byte(ssdStats))
			} else {
				w.Write([]byte(`{"models":[{"id":"a"}]}`))
			}
		default:
			w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	ec := engine.Config{ID: 1, Name: "studio", Type: engine.TypeOMLX, BaseURL: srv.URL, APIKey: liveKey}
	useEngines(t, []engine.Config{ec}, map[int]engine.Engine{1: engine.NewAdapter(ec, 2)})
	_, r := oneServer(t)
	body := serve(r, adminGet(t, "/admin/engines/1/config")).Body.String()
	if !strings.Contains(body, `data-path="server.port"`) || !strings.Contains(body, "22.6 GB of 200.0 GB") || !strings.Contains(body, `<option value="a"`) {
		t.Errorf("the tab read oMLX one thing at a time: %s", between(body, `<section class="card" data-card="settings"`, `<details`))
	}
}

// Delete SSD cache answers in its own row, next to the button: the card's
// status line is at the bottom of a long card, and scrolling to it took the
// page away from the Cache section.
func TestSSDCacheAnswersInItsRow(t *testing.T) {
	row := between(ssdBody(t, ssdStats), `<div class="os-row os-ssd"`, `</details>`)
	if !strings.Contains(row, `<p class="models-flash cfg-flash os-ssd-flash" role="status" aria-live="polite"></p>`) {
		t.Errorf("the SSD cache row has no status line: %s", row)
	}
	js := settingsScript(t)
	act := between(js, "case 'clear-ssd-cache'", "case 'keycreate'")
	if !strings.Contains(act, ".os-ssd-flash") {
		t.Errorf("the answer does not go to the row: %s", act)
	}
	sayFn := between(js, "function say(", "\n    }")
	for _, want := range []string{"function say(card, text, bad, here)", `'"] > .cfg-flash'`, "if (!here) f.scrollIntoView("} {
		if !strings.Contains(sayFn, want) {
			t.Errorf("say lacks %q: %s", want, sayFn)
		}
	}
	css, err := os.ReadFile("../../static/gateway42.css")
	if err != nil {
		t.Fatal(err)
	}
	// The status line's own bottom margin would open a gap under the row's explanation.
	if m := between(string(css), ".os-lab .models-flash {", "}"); !strings.Contains(m, "margin: 0") {
		t.Errorf("the row's status line keeps its margin: %q", m)
	}
}

// settingsScript is the Settings tab's script: from its opening comment to the
// next script on the page.
func settingsScript(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../templates/engines.html")
	if err != nil {
		t.Fatal(err)
	}
	js := between(string(b), "// Settings tab, the oMLX cards", "// Engine header (every tab)")
	if js == "" {
		t.Fatal("no Settings tab script")
	}
	return js
}

// The snapshot, maintenance and sub-key actions change nothing in the settings
// card: their reload keeps it, unsaved edits and all. Save, Discard and
// Restore change the settings, so theirs rebuilds it.
func TestOtherActionsKeepUnsavedEdits(t *testing.T) {
	js := settingsScript(t)
	ld := between(js, "async function load(", "\n    function ")
	for _, want := range []string{"async function load(note, card, keep)", `'[data-card="settings"]'`, ".replaceWith(", "changes()"} {
		if !strings.Contains(ld, want) {
			t.Errorf("load lacks %q", want)
		}
	}
	if strings.Contains(ld, "root.innerHTML = await resp.text()") {
		t.Error("load still replaces every card at once")
	}
	if c := between(ld, "} catch (e) {", "root.innerHTML"); !strings.Contains(c, "keep &&") {
		t.Errorf("a refresh that fails wipes held edits: %s", c)
	}
	tail := between(js, "if (r.ok) await load(", ";")
	if !strings.Contains(tail, "card !== 'settings'") || !strings.Contains(tail, "!== 'restore'") {
		t.Errorf("the reload after an action does not keep the settings card: %s", tail)
	}
	if !strings.Contains(js, "case 'discard': await load(); return;") {
		t.Error("Discard no longer rebuilds the settings card")
	}
}
