package web

import (
	"gateway42/internal/engine"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func enginesSetup(t *testing.T) {
	t.Helper()
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withLiveEngines(t, newLiveOMLX(t)) // 1 studio (oMLX, this Mac), 2 cloud (OpenAI-compatible)
}

// engineList is the list of engines beside the selected one.
func engineList(body string) string { return between(body, `class="eng-list"`, `</nav>`) }

// TestEngineListKeepsTheTab: the list has every engine, marks the selected
// one, and links each engine to the current tab when it has that tab.
func TestEngineListKeepsTheTab(t *testing.T) {
	enginesSetup(t)
	for _, c := range []struct{ path, selected, studio, cloud string }{
		{"/admin/engines", "1", "/admin/engines?engine=1", "/admin/engines?engine=2"},
		{"/admin/engines?engine=2", "2", "/admin/engines?engine=1", "/admin/engines?engine=2"},
		{"/admin/engines/models?engine=1", "1", "/admin/engines/models?engine=1", "/admin/engines?engine=2"},
		{"/admin/engines/config?engine=2", "2", "/admin/engines/config?engine=1", "/admin/engines/config?engine=2"},
		{"/admin/engines/service?engine=1", "1", "/admin/engines/service?engine=1", "/admin/engines?engine=2"},
		{"/admin/engines/add", "", "/admin/engines?engine=1", "/admin/engines?engine=2"},
	} {
		list := engineList(serveEngines(t, adminGet(t, c.path)).Body.String())
		for _, want := range []string{`href="` + c.studio + `"`, `href="` + c.cloud + `"`, "studio", "cloud", "oMLX", "OpenAI-compatible"} {
			if !strings.Contains(list, want) {
				t.Errorf("%s: list lacks %s: %s", c.path, want, list)
			}
		}
		selected := ""
		for _, item := range strings.Split(list, "<a ")[1:] {
			if strings.Contains(item, `aria-current="true"`) {
				selected += between(item, `data-engine="`, `" data-state`)
			}
		}
		if !strings.HasSuffix(selected, c.selected) || (c.selected == "") != (selected == "") {
			t.Errorf("%s: selected %q, want %q", c.path, selected, c.selected)
		}
	}
}

// TestEngineListRemoves: every engine in the list has its own remove button,
// on every tab, and the form says which engine the page shows, so removing
// another one can come back to it.
func TestEngineListRemoves(t *testing.T) {
	enginesSetup(t)
	for path, shown := range map[string]string{
		"/admin/engines?engine=2":        "2",
		"/admin/engines/models?engine=1": "1",
		"/admin/engines/add":             "0",
	} {
		list := engineList(serveEngines(t, adminGet(t, path)).Body.String())
		for _, n := range []string{`action="/admin/engine-remove"`, `name="_csrf" value="` + testCSRF + `"`} {
			if got := strings.Count(list, n); got != 2 {
				t.Errorf("%s: %d of %s in the list, want one per engine", path, got, n)
			}
		}
		for id, name := range map[string]string{"1": "studio", "2": "cloud"} {
			form := between(list, `name="engine_id" value="`+id+`"`, `</form>`)
			for _, want := range []string{`name="selected" value="` + shown + `"`, `aria-label="Remove ` + name + `"`} {
				if !strings.Contains(form, want) {
					t.Errorf("%s: %s's remove form lacks %s: %s", path, name, want, form)
				}
			}
		}
	}
}

// TestRemoveComesBackToShownEngine: removing an engine from the list while
// another is shown comes back to the shown one; removing the shown one, or
// naming none or one that is not there, goes to the engines page.
func TestRemoveComesBackToShownEngine(t *testing.T) {
	withSessionStore(t)
	withTestDB(t)
	for _, c := range []struct{ remove, shown, want string }{
		{"1", "2", "/admin/engines?engine=2"},
		{"2", "2", "/admin/engines"},
		{"1", "", "/admin/engines"},
		{"1", "0", "/admin/engines"},
		{"1", "9", "/admin/engines"},
		{"1", "x", "/admin/engines"},
	} {
		if err := engineReg.Save(twoEngines); err != nil {
			t.Fatalf("seed: %v", err)
		}
		form := url.Values{"engine_id": {c.remove}}
		if c.shown != "" {
			form.Set("selected", c.shown)
		}
		rr := httptest.NewRecorder()
		testServer().handleRemoveEngine(rr, adminPost(t, "/admin/engine-remove", form))
		if loc := rr.Header().Get("Location"); loc != c.want {
			t.Errorf("remove %s showing %q: redirect to %q, want %q", c.remove, c.shown, loc, c.want)
		}
		if got := storedEngines(t); len(got) != 1 || got[0].ID == mustAtoi(t, c.remove) {
			t.Errorf("remove %s showing %q: stored %+v", c.remove, c.shown, got)
		}
	}
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestFirstEngineSelected: without ?engine= the first in the list is shown,
// whatever its type.
func TestFirstEngineSelected(t *testing.T) {
	enginesSetup(t)
	cc := engine.Config{ID: 5, Name: "cloud", Type: engine.TypeOpenAICompat, BaseURL: "http://127.0.0.1:1"}
	om := engine.Config{ID: 6, Name: "studio", Type: engine.TypeOMLX, BaseURL: "http://127.0.0.1:1"}
	useEngines(t, []engine.Config{cc, om}, map[int]engine.Engine{5: engine.NewAdapter(cc, 2), 6: engine.NewAdapter(om, 2)})
	if body := serveEngines(t, adminGet(t, "/admin/engines")).Body.String(); !strings.Contains(body, `id="eng-name">cloud</h1>`) {
		t.Error("the first engine in the list is not the page's title")
	}
}

// TestEngineSettingsTab: both engine types have their connection and removal
// on Settings, in the first response, without the API key; only oMLX has the
// server cards.
func TestEngineSettingsTab(t *testing.T) {
	enginesSetup(t)
	for id, c := range map[string]struct {
		name, typ string
		omlx      bool
	}{"1": {"studio", "omlx", true}, "2": {"cloud", "openai_compat", false}} {
		rec := serveEngines(t, adminGet(t, "/admin/engines/config?engine="+id))
		body := rec.Body.String()
		if rec.Code != 200 {
			t.Fatalf("engine %s: %d", id, rec.Code)
		}
		for _, want := range []string{
			`id="eng-name">` + c.name + `</h1>`, `aria-current="page">Settings</a>`,
			`action="/admin/engine-settings"`, `name="engine_id" value="` + id + `"`, `value="` + c.name + `"`,
			`<option value="` + c.typ + `" selected>`, "Leave blank to keep the current key",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: Settings lacks %q", c.name, want)
			}
		}
		// The engine list has remove forms too, so look in the card itself.
		card := between(body, `id="set-remove"`, `</section>`)
		for _, want := range []string{`action="/admin/engine-remove"`, "Remove " + c.name} {
			if !strings.Contains(card, want) {
				t.Errorf("%s: the Remove card lacks %q", c.name, want)
			}
		}
		if got := strings.Contains(body, `id="config"`) && strings.Contains(body, `href="#set-server"`); got != c.omlx {
			t.Errorf("%s: oMLX server cards %v, want %v", c.name, got, c.omlx)
		}
		if strings.Contains(body, liveKey) {
			t.Errorf("%s: Settings leaks the API key", c.name)
		}
	}
}

// TestUnusableEngineKeepsSettings: an engine gateway42 has no adapter for can
// still be corrected or removed, and offers nothing else.
func TestUnusableEngineKeepsSettings(t *testing.T) {
	enginesSetup(t)
	useEngines(t, []engine.Config{{ID: 3, Name: "old", Type: "gone", BaseURL: "http://127.0.0.1:1"}}, map[int]engine.Engine{})
	rec := serveEngines(t, adminGet(t, "/admin/engines"))
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusFound || loc != "/admin/engines/config?engine=3" {
		t.Fatalf("overview: %d %q, want its Settings", rec.Code, loc)
	}
	body := serveEngines(t, adminGet(t, "/admin/engines/config?engine=3")).Body.String()
	if !strings.Contains(between(body, `id="set-remove"`, `</section>`), "Remove old") || strings.Contains(body, ">Overview</a>") || strings.Contains(body, `id="eng-head-body"`) {
		t.Error("an unusable engine should show Settings alone")
	}
}

func TestEngineAddPage(t *testing.T) {
	enginesSetup(t)
	body := serveEngines(t, adminGet(t, "/admin/engines/add")).Body.String()
	if !strings.Contains(body, `name="engine_id" value=""`) || !strings.Contains(body, "Add an engine</h1>") {
		t.Error("no empty add form")
	}
	if strings.Contains(body, `id="eng-head"`) {
		t.Error("the add page shows an engine header")
	}

	// With no engine, every address of the page is the add form, alone.
	useEngines(t, nil, map[int]engine.Engine{})
	for _, p := range []string{"/admin/engines", "/admin/engines/models", "/admin/engines/config?engine=1", "/admin/engines/add"} {
		rec := serveEngines(t, adminGet(t, p))
		body := rec.Body.String()
		if rec.Code != 200 || !strings.Contains(body, `id="engine-settings-form"`) || !strings.Contains(body, "No engine configured") || strings.Contains(body, `class="eng-list"`) {
			t.Errorf("%s without engines: %d, not the add form alone", p, rec.Code)
		}
	}
}

func TestEnginesManageRedirects(t *testing.T) {
	enginesSetup(t)
	for from, to := range map[string]string{"": "/admin/engines", "?engine=2": "/admin/engines?engine=2", "?engine=//x": "/admin/engines"} {
		rec := serveEngines(t, adminGet(t, "/admin/engines/manage"+from))
		if loc := rec.Header().Get("Location"); rec.Code != http.StatusFound || loc != to {
			t.Errorf("manage%s: %d %q, want %q", from, rec.Code, loc, to)
		}
	}
}

// TestEngineFormsReturn: each form comes back to where its result shows, and
// an error to the form itself.
func TestEngineFormsReturn(t *testing.T) {
	withSessionStore(t)
	withTestDB(t)
	initTemplates()
	useEngines(t, nil, nil)
	ws := testServer()
	form := func(id, base string) url.Values {
		return url.Values{"engine_id": {id}, "engine_type": {"openai_compat"}, "engine_name": {"lm"}, "base_url": {base}}
	}
	const u = "http://127.0.0.1:1/v1"
	for _, c := range []struct {
		name string
		h    http.HandlerFunc
		form url.Values
		want string
	}{
		{"test with none saved", ws.handleEngineTest, nil, "/admin/engines"},
		{"add, no URL", ws.handleEngineSettings, form("", ""), "/admin/engines/add"},
		{"add", ws.handleEngineSettings, form("", u), "/admin/engines?engine=1"},
		{"edit, no URL", ws.handleEngineSettings, form("1", ""), "/admin/engines/config?engine=1"},
		{"edit", ws.handleEngineSettings, form("1", u), "/admin/engines/config?engine=1"},
		{"edit unknown", ws.handleEngineSettings, form("9", u), "/admin/engines"},
		{"remove", ws.handleRemoveEngine, url.Values{"engine_id": {"1"}}, "/admin/engines"},
	} {
		rr := httptest.NewRecorder()
		req := adminGet(t, "/admin/engine-test")
		if c.form != nil {
			req = adminPost(t, "/admin/engine-settings", c.form)
		}
		c.h(rr, req)
		if loc := rr.Header().Get("Location"); loc != c.want {
			t.Errorf("%s: redirect to %q, want %q", c.name, loc, c.want)
		}
	}
}

// TestSidebarEngineBox: its engines link to their page; the Engines page,
// which lists them itself, leaves the box out.
func TestSidebarEngineBox(t *testing.T) {
	enginesSetup(t)
	box := between(serveEngines(t, adminGet(t, "/admin/help")).Body.String(), `class="engine-box"`, `</section>`)
	if !strings.Contains(box, `href="/admin/engines?engine=2"`) {
		t.Errorf("the engine box does not link to the engines: %s", box)
	}
	if strings.Contains(serveEngines(t, adminGet(t, "/admin/engines")).Body.String(), `class="engine-box"`) {
		t.Error("the Engines page shows the sidebar's engine box too")
	}
}

// TestSettingsPageHasNoEngineSections: Settings keeps the admin password and
// the reset; the engine sections moved to the Engines page.
func TestSettingsPageHasNoEngineSections(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withLiveEngines(t, newLiveOMLX(t))
	body := serveEngines(t, adminGet(t, "/admin/settings-page")).Body.String()
	for _, gone := range []string{"Inference Engine Settings", `id="engine-settings-form"`, `action="/admin/engine-remove"`} {
		if strings.Contains(body, gone) {
			t.Errorf("settings page still has %q", gone)
		}
	}
	for _, want := range []string{"Change Admin Password", `name="next" value="settings_page"`} {
		if !strings.Contains(body, want) {
			t.Errorf("settings page lacks %q", want)
		}
	}
}

func TestEngineFormTakesMfluxible(t *testing.T) {
	withSessionStore(t)
	withTestDB(t)
	testServer().handleEngineSettings(httptest.NewRecorder(), adminPost(t, "/admin/engine-settings", url.Values{
		"engine_type": {engine.TypeMfluxible}, "engine_name": {"mfluxible"},
		"base_url": {"http://127.0.0.1:8420/v1"},
	}))
	if got := storedEngines(t); len(got) != 1 || got[0].Type != engine.TypeMfluxible || got[0].BaseURL != "http://127.0.0.1:8420/v1" {
		t.Fatalf("stored %+v, want one mfluxible engine", got)
	}

	rr := httptest.NewRecorder()
	testServer().handleEngineSettings(rr, adminPost(t, "/admin/engine-settings", url.Values{
		"engine_type": {"ollama"}, "engine_name": {"old"}, "base_url": {"http://127.0.0.1:11434"},
	}))
	if f := flashesFrom(t, rr); !strings.Contains(f, "Invalid engine type") {
		t.Errorf("flash = %q, want Invalid engine type", f)
	}
	if got := storedEngines(t); len(got) != 1 {
		t.Errorf("stored %d engines after a rejected type, want 1", len(got))
	}
}

func TestAddFormOffersMfluxible(t *testing.T) {
	withSessionStore(t)
	withTestDB(t)
	initTemplates()
	rr := httptest.NewRecorder()
	testServer().handleEngineAdd(rr, adminGet(t, "/admin/engines/add"))
	body := rr.Body.String()
	if !strings.Contains(body, `<option value="mfluxible">mfluxible (images)</option>`) {
		t.Errorf("the add form offers no mfluxible option:\n%s", body)
	}
	for _, want := range []string{`<option value="omlx"`, `<option value="openai_compat"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the add form lost %s", want)
		}
	}
}
