package web

import (
	"io/fs"
	"strings"
	"testing"
)

// Light/dark mode, as org42.net does it: every page sets data-theme in <head>
// before first paint, carries the toggle button the script wires by id, loads
// that script, and shows the colour logo. The stylesheet defines the light
// tokens on :root and the dark ones under [data-theme="dark"].
func TestPagesCarryThemeToggle(t *testing.T) {
	initTemplates()
	pages := map[string]struct {
		tmpl, entry string
		data        interface{}
	}{
		"login":     {"login", "login.html", LoginData{}},
		"dashboard": {"dashboard", "base.html", DashboardData{}},
	}
	for name, p := range pages {
		var sb strings.Builder
		if err := tmpls[p.tmpl].ExecuteTemplate(&sb, p.entry, p.data); err != nil {
			t.Fatalf("%s: render: %v", name, err)
		}
		out := sb.String()
		head, _, _ := strings.Cut(out, "</head>")
		if !strings.Contains(head, "localStorage.getItem('theme')") {
			t.Errorf("%s: no theme script in <head> (pages would flash the wrong theme)", name)
		}
		for _, want := range []string{
			`id="darkModeToggle"`,
			`class="icon-sun"`,
			`class="icon-moon"`,
			`src="/static/js/theme.js"`,
			`src="/images/gw42-color.png"`,
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: missing %q", name, want)
			}
		}
	}
}

func TestThemeAssetsEmbedded(t *testing.T) {
	js, err := fs.ReadFile(staticFS, "static/js/theme.js")
	if err != nil {
		t.Fatalf("theme.js not embedded: %v", err)
	}
	if !strings.Contains(string(js), "getElementById('darkModeToggle')") {
		t.Error("theme.js does not wire the darkModeToggle button")
	}
	if _, err := fs.ReadFile(imageFS, "images/gw42-color.png"); err != nil {
		t.Errorf("colour logo not embedded: %v", err)
	}
	// Both themes and the toggle's styling come from the vendored org42.net sheet.
	css, err := fs.ReadFile(staticFS, "static/org42.css")
	if err != nil {
		t.Fatal(err)
	}
	s := string(css)
	if !strings.Contains(s, ".dark-mode-toggle {") {
		t.Error("org42.css has no .dark-mode-toggle rule")
	}
	root, rest, ok := strings.Cut(s, `[data-theme="dark"] {`)
	if !ok {
		t.Fatal(`stylesheet has no [data-theme="dark"] token block`)
	}
	if !strings.Contains(root, "--md-surface: #FAFBFC") {
		t.Error(":root is not the light theme (org42.net surface #FAFBFC)")
	}
	if !strings.Contains(rest, "--md-surface: #0B1622") {
		t.Error(`[data-theme="dark"] does not hold the dark surface #0B1622`)
	}
}
