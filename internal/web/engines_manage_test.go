package web

import (
	"gateway42/internal/engine"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// TestEnginesManageTab: the engine list and the add/edit form, moved from
// Settings, are the Engines page's Manage engines tab.
func TestEnginesManageTab(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withLiveEngines(t, newLiveOMLX(t))
	rec := serveEngines(t, adminGet(t, "/admin/engines/manage?engine=1"))
	body := rec.Body.String()
	if rec.Code != 200 {
		t.Fatalf("manage tab: %d %s", rec.Code, body)
	}
	for _, want := range []string{
		`aria-current="page">Manage engines</a>`,
		`id="eng-head" data-engine-id="1"`,
		`<h2 id="eng-list-h">Engines</h2>`,
		`<h2 id="eng-form-h">Add an engine</h2>`,
		`id="engine-settings-form"`, `action="/admin/engine-settings"`, `<option value="omlx">oMLX</option>`,
		`action="/admin/engine-remove"`, `href="/admin/engine-test"`,
		`href="/admin/engines/models?engine=1"`, // an oMLX engine links to its Models tab
	} {
		if !strings.Contains(body, want) {
			t.Errorf("manage tab lacks %q", want)
		}
	}
	list := between(body, `aria-labelledby="eng-list-h"`, `</section>`)
	for _, name := range []string{"studio", "cloud"} {
		if !strings.Contains(list, name) {
			t.Errorf("engine list lacks %s", name)
		}
	}
	if got := strings.Count(list, `class="btn btn-outline btn-small engine-edit"`); got != 2 {
		t.Errorf("%d Edit buttons, want one per engine (2)", got)
	}
	// Header and cell counts match, or the columns shift.
	head, rows, _ := strings.Cut(list, "<tbody>")
	first, _, _ := strings.Cut(rows, "</tr>")
	if strings.Count(head, "</th>") != 4 || strings.Count(first, "</td>") != 4 {
		t.Errorf("engine table: %d headers, %d cells in the first row; want 4 and 4", strings.Count(head, "</th>"), strings.Count(first, "</td>"))
	}
	if strings.Contains(body, liveKey) {
		t.Error("the manage tab leaks an engine's API key")
	}
	if strings.Contains(body, `aria-label="Other engines"`) {
		t.Error("the other-engines strip is still there; the engine list replaces it")
	}
}

// TestEnginesEmptyStateOffersAddForm: with no engine the page offers the add
// form itself, instead of sending the admin to Settings; the Manage engines
// tab lists an OpenAI-compatible engine alongside the form.
func TestEnginesEmptyStateOffersAddForm(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	useEngines(t, nil, map[int]engine.Engine{})
	body := serveEngines(t, adminGet(t, "/admin/engines")).Body.String()
	if !strings.Contains(body, `id="engine-settings-form"`) || !strings.Contains(body, "No engine configured") {
		t.Error("/admin/engines: empty state lacks the add form")
	}
	if strings.Contains(body, `href="/admin/settings-page">Open Settings`) {
		t.Error("/admin/engines: empty state still sends the admin to Settings")
	}

	cc := engine.Config{ID: 2, Name: "cloud", Type: engine.TypeOpenAICompat, BaseURL: "http://127.0.0.1:1"}
	useEngines(t, []engine.Config{cc}, map[int]engine.Engine{2: engine.NewAdapter(cc, 2)})
	body = serveEngines(t, adminGet(t, "/admin/engines/manage")).Body.String()
	if !strings.Contains(body, `id="engine-settings-form"`) || !strings.Contains(between(body, `aria-labelledby="eng-list-h"`, `</section>`), "cloud") {
		t.Error("/admin/engines/manage: lacks the add form or the engine list")
	}
}

// TestEngineFormsReturnToEnginesPage: saving, removing and testing engines
// land on the Manage engines tab, where the forms now are.
func TestEngineFormsReturnToEnginesPage(t *testing.T) {
	withSessionStore(t)
	withTestDB(t)
	initTemplates()
	useEngines(t, nil, nil)
	ws := testServer()
	cases := []struct {
		name string
		run  func(http.ResponseWriter)
	}{
		{"add", func(w http.ResponseWriter) {
			ws.handleEngineSettings(w, adminPost(t, "/admin/engine-settings", url.Values{
				"engine_type": {"openai_compat"}, "engine_name": {"lm"}, "base_url": {"http://127.0.0.1:1234/v1"}}))
		}},
		{"remove", func(w http.ResponseWriter) {
			ws.handleRemoveEngine(w, adminPost(t, "/admin/engine-remove", url.Values{"engine_id": {"1"}}))
		}},
		{"test with none saved", func(w http.ResponseWriter) {
			ws.handleEngineTest(w, adminGet(t, "/admin/engine-test"))
		}},
	}
	for _, c := range cases {
		rr := httptest.NewRecorder()
		c.run(rr)
		if loc := rr.Header().Get("Location"); loc != "/admin/engines/manage" {
			t.Errorf("%s: redirect to %q, want /admin/engines/manage", c.name, loc)
		}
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
	for _, want := range []string{"Change Admin Password", `name="next" value="settings_page"`, `href="/admin/engines/manage"`} {
		if !strings.Contains(body, want) {
			t.Errorf("settings page lacks %q", want)
		}
	}
}
