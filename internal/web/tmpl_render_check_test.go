package web

import (
	"gateway42/internal/engine"
	"io/fs"
	"strings"
	"testing"
)

// Renders the settings page against the data handleAdminSettingsPage builds.
// html/template resolves fields at render time, not compile time, so without
// this a mistyped field is a 500 in the admin UI that `go build` and `go vet`
// both report as clean. The engine list and form moved to the Engines page
// (engines_manage_test.go covers them there).
func TestRenderSettingsPage(t *testing.T) {
	initTemplates()
	tmpl := tmpls["settings"]
	if tmpl == nil {
		t.Fatal("settings template not registered")
	}
	var sb strings.Builder
	if err := tmpl.ExecuteTemplate(&sb, "base.html", SettingsData{BaseData: BaseData{CurrentPath: "/admin/settings-page"}}); err != nil {
		t.Fatalf("render settings: %v", err)
	}
	out := sb.String()
	for _, want := range []string{`action="/admin/change-password"`, `name="next" value="settings_page"`, `href="/admin/engines/add"`} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered settings page missing %q", want)
		}
	}
	for _, gone := range []string{`action="/admin/engine-settings"`, `action="/admin/omlx-model-action"`, `id="search-model-name"`} {
		if strings.Contains(out, gone) {
			t.Errorf("settings page still contains %q", gone)
		}
	}
}

// initTemplates uses template.Must, so a parse error in any page — including
// base.html, which this change touched — panics here rather than at startup.
func TestAllPagesParse(t *testing.T) {
	initTemplates()
	for _, page := range []string{"dashboard", "clients", "settings", "logs", "help", "confirm_delete", "api_key", "login"} {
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

	// No page has a footer.
	for _, gone := range []string{"<footer", "site-footer"} {
		if strings.Contains(out, gone) {
			t.Errorf("%s is still in the markup: pages have no footer", gone)
		}
	}
}

// Pages have no footer, so neither stylesheet styles one.
func TestStylesheetsHaveNoFooterRules(t *testing.T) {
	for _, name := range []string{"static/org42.css", "static/gateway42.css"} {
		b, err := fs.ReadFile(staticFS, name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if strings.Contains(strings.ToLower(line), "footer") {
				t.Errorf("%s:%d still mentions a footer: %s", name, i+1, strings.TrimSpace(line))
			}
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
		".main-content", ".content-wrap",
	} {
		if !strings.Contains(css, want+" ") && !strings.Contains(css, want+" {") {
			t.Errorf("stylesheet does not define %s, which base.html uses", want)
		}
	}
	for _, gone := range []string{".site-header", ".header-inner", ".header-logo", ".header-wordmark", ".header-actions", ".site-footer"} {
		if strings.Contains(css, gone) {
			t.Errorf("stylesheet still styles %s for markup that no longer exists", gone)
		}
	}
}

// A class defined twice in the stylesheet takes its later values everywhere:
// a second .btn-icon rule (for the Models tab's icons) once squeezed the
// dashboard's round icon buttons to 16 px wide. Each of these shared
// component classes is defined once.
func TestStylesheetDefinesSharedClassesOnce(t *testing.T) {
	b, err := fs.ReadFile(staticFS, "static/gateway42.css")
	if err != nil {
		t.Fatalf("read stylesheet: %v", err)
	}
	css := string(b)
	for _, sel := range []string{".btn-icon", ".btn-icon svg", ".btn-small", ".btn-danger", ".card-stack"} {
		if n := strings.Count(css, "\n"+sel+" {"); n != 1 {
			t.Errorf("%s is defined %d times, want once", sel, n)
		}
	}
}
