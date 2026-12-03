package web

import (
	"gateway42/internal/engine"
	"io/fs"
	"strings"
	"testing"
)

// Renders the settings page against the same data shape
// handleAdminSettingsPage builds. html/template resolves fields at render
// time, not compile time, so without this a mistyped field is a 500 in the
// admin UI that `go build` and `go vet` both report as clean.
func TestRenderSettingsPage(t *testing.T) {
	initTemplates()

	tmpl := tmpls["settings"]
	if tmpl == nil {
		t.Fatal("settings template not registered")
	}

	data := SettingsData{
		BaseData: BaseData{CurrentPath: "/admin/settings-page"},
		Engines: []engine.Config{
			{ID: 1, Name: "mac-studio", Type: engine.TypeOMLX, BaseURL: "http://127.0.0.1:8000"},
			{ID: 2, Name: "lmstudio", Type: engine.TypeOpenAICompat, BaseURL: "http://127.0.0.1:1234/v1"},
			{ID: 3, Name: "dead-engine", Type: engine.TypeOMLX, BaseURL: "http://127.0.0.1:9"},
		},
		EngineURLs:   map[string]string{"1": "http://127.0.0.1:8000", "2": "http://127.0.0.1:1234/v1", "3": "http://127.0.0.1:9"},
		EngineStatus: map[string]bool{"1": true, "2": true, "3": false},
		EngineModelDetails: map[string][]engine.ModelDetail{
			"1": {{Name: "Qwen3-8B-4bit", Size: "4.6 GB", Manageable: true, Loaded: true},
				{Name: "gemma-3-12b", Size: "", Manageable: true}},
			"2": {{Name: "qwen3-coder", Size: "N/A"}},
			"3": {},
		},
		SearchResults: []engine.ModelDetail{},
	}

	var sb strings.Builder
	if err := tmpl.ExecuteTemplate(&sb, "base.html", data); err != nil {
		t.Fatalf("render settings: %v", err)
	}
	out := sb.String()

	// Each oMLX model carries its actions, bound to the right engine id:
	// unload for a loaded model, load for one that is not, delete for both.
	for _, want := range []string{
		`action="/admin/omlx-model-action"`,
		`name="engine_id" value="1"`,
		`name="model" value="Qwen3-8B-4bit"`,
		`name="model" value="gemma-3-12b"`,
		`name="action" value="unload"`,
		`name="action" value="load"`,
		`name="action" value="delete"`,
		`<option value="omlx">oMLX</option>`,
		`<th>Actions</th>`,
		`name="next" value="settings_page"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered settings page missing %q", want)
		}
	}
	if strings.Count(out, `name="action" value="unload"`) != 1 || strings.Count(out, `name="action" value="load"`) != 1 {
		t.Error("load/unload must follow each model's state")
	}
	if strings.Contains(out, `name="model" value="qwen3-coder"`) {
		t.Error("model actions rendered for a non-oMLX engine")
	}
	for _, gone := range []string{"ollama", "Ollama", `name="port"`} {
		if strings.Contains(out, gone) {
			t.Errorf("settings page still contains %q", gone)
		}
	}

	// Every engine is editable, and the download target offers only oMLX hosts.
	if got := strings.Count(out, `class="btn btn-outline btn-small engine-edit"`); got != 3 {
		t.Errorf("got %d Edit buttons, want one per engine (3)", got)
	}
	for _, want := range []string{
		`<option value="1">Download to: mac-studio</option>`,
		`<option value="3">Download to: dead-engine</option>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("download-target selector missing %q", want)
		}
	}
	if strings.Contains(out, `Download to: lmstudio`) {
		t.Error("download-target selector offers a non-oMLX engine")
	}

	// The stored upstream credential must never reach the page.
	data.Engines[1].APIKey = "sk-must-not-render"
	sb.Reset()
	if err := tmpl.ExecuteTemplate(&sb, "base.html", data); err != nil {
		t.Fatalf("render settings: %v", err)
	}
	if strings.Contains(sb.String(), "sk-must-not-render") {
		t.Error("an engine's API key was rendered into the settings page")
	}

	// Header/cell arity must match in the model-management table, or columns
	// silently shift (the Remove button used to sit under the "Models" header
	// with a fourth, unheadered cell after it). Scoped to the first table on
	// the page; the search-results table below it has its own headers.
	head, rows, _ := strings.Cut(out, "<tbody>")
	if got := strings.Count(head, "</th>"); got != 4 {
		t.Errorf("model-management table: got %d <th>, want 4", got)
	}
	firstRow, _, _ := strings.Cut(rows, "</tr>")
	if got := strings.Count(firstRow, "</td>"); got != 4 {
		t.Errorf("model-management row: got %d <td>, want 4", got)
	}

}

// initTemplates uses template.Must, so a parse error in any page — including
// base.html, which this change touched — panics here rather than at startup.
func TestAllPagesParse(t *testing.T) {
	initTemplates()
	for _, page := range []string{"dashboard", "settings", "logs", "help", "confirm_delete", "api_key", "login"} {
		if tmpls[page] == nil {
			t.Errorf("%s: template not registered", page)
		}
	}
}

// The sidebar carries everything around the page: brand, navigation, engine
// status and logout (the Org42. dark redesign, docs/design/org42-dark.md). The
// top header bar is gone; bringing it back without removing the sidebar's copy
// would show the brand and the logout twice on every admin page.
func TestSidebarCarriesBrandNavAndLogout(t *testing.T) {
	initTemplates()
	tmpl := tmpls["dashboard"]
	if tmpl == nil {
		t.Fatal("dashboard template not registered")
	}

	data := DashboardData{BaseData: BaseData{
		CurrentPath: "/admin/panel",
		CSRFToken:   "tok",
		NavEngines:  []engine.NavEngine{{Name: "oMLX", State: "online"}},
	}}
	var sb strings.Builder
	if err := tmpl.ExecuteTemplate(&sb, "base.html", data); err != nil {
		t.Fatalf("render: %v", err)
	}
	out := sb.String()

	// Everything up to the end of the sidebar is the sidebar.
	sidebar, _, ok := strings.Cut(out, "</aside>")
	if !ok || !strings.Contains(sidebar, `<aside class="sidebar">`) {
		t.Fatal("no sidebar in the rendered page")
	}
	for _, want := range []string{
		`class="brand-block"`,
		`class="brand-logo"`,
		`An opinionated gateway to local LLMs.`,
		`aria-current="page"`,
		`class="engine-row engine-online"`,
		"oMLX",
	} {
		if !strings.Contains(sidebar, want) {
			t.Errorf("sidebar missing %q", want)
		}
	}

	// Logout must stay a CSRF-carrying POST: v2.1 submitted it with GET, which
	// is what logout_test.go exists to stop.
	if !strings.Contains(sidebar, `<form class="logout-form" action="/logout" method="post">`) {
		t.Error("logout is not a CSRF-carrying POST inside the sidebar")
	}
	if !strings.Contains(sidebar, `name="_csrf" value="tok"`) {
		t.Error("logout form lost its CSRF token")
	}
	if got := strings.Count(out, `action="/logout"`); got != 1 {
		t.Errorf("got %d logout forms, want exactly 1", got)
	}

	// The brand renders once, and the old header bar is gone.
	if got := strings.Count(out, "An opinionated gateway"); got != 1 {
		t.Errorf("got %d taglines, want exactly 1", got)
	}
	for _, gone := range []string{"site-header", "header-logo", "header-actions", "logo-lift"} {
		if strings.Contains(out, gone) {
			t.Errorf("%s is still in the markup: the header bar did not fully move to the sidebar", gone)
		}
	}
}

// The stylesheet is not compiled against the templates, so a class the markup
// uses and the CSS stopped defining is invisible to every other check here.
func TestStylesheetDefinesTheLayoutClasses(t *testing.T) {
	b, err := fs.ReadFile(staticFS, "static/gateway42.css")
	if err != nil {
		t.Fatalf("read stylesheet: %v", err)
	}
	css := string(b)

	for _, want := range []string{
		".app-shell", ".sidebar", ".brand-block", ".brand-logo", ".brand-tagline",
		".sidebar-nav", ".engine-box", ".sidebar-account", ".logout-form",
		".main-content", ".content-wrap", ".site-footer",
	} {
		if !strings.Contains(css, want+" ") && !strings.Contains(css, want+" {") {
			t.Errorf("stylesheet does not define %s, which base.html uses", want)
		}
	}
	for _, gone := range []string{".site-header", ".header-inner", ".header-logo", ".header-wordmark", ".header-actions"} {
		if strings.Contains(css, gone) {
			t.Errorf("stylesheet still styles %s for markup that no longer exists", gone)
		}
	}
}
