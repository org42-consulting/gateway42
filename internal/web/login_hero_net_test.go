package web

import (
	"io/fs"
	"strings"
	"testing"
)

// The login page carries the org42.net hero network animation: a canvas the
// script finds by id, the script itself, and the script embedded in the binary
// (static/ is go:embed'ed, so a missing file would 404 only at runtime).
func TestLoginPageHasHeroNet(t *testing.T) {
	initTemplates()
	var sb strings.Builder
	if err := tmpls["login"].ExecuteTemplate(&sb, "login.html", LoginData{}); err != nil {
		t.Fatalf("render login: %v", err)
	}
	out := sb.String()
	for _, want := range []string{
		`<html data-theme="dark">`, // hero-net.js picks its dark synapse colour from this
		`id="heroNet"`,
		`src="/static/js/hero-net.js"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("login page missing %q", want)
		}
	}

	assertHeroNetEmbedded(t)
}

// The animation belongs to the login page only: the dashboard must neither
// draw the canvas nor load the script.
func TestDashboardHasNoHeroNet(t *testing.T) {
	initTemplates()
	var sb strings.Builder
	data := DashboardData{BaseData: BaseData{CurrentPath: "/admin/panel"}}
	if err := tmpls["dashboard"].ExecuteTemplate(&sb, "base.html", data); err != nil {
		t.Fatalf("render dashboard: %v", err)
	}
	for _, gone := range []string{"heroNet", "hero-net", "hero-backdrop"} {
		if strings.Contains(sb.String(), gone) {
			t.Errorf("dashboard still contains %q", gone)
		}
	}
}

func assertHeroNetEmbedded(t *testing.T) {
	t.Helper()
	js, err := fs.ReadFile(staticFS, "static/js/hero-net.js")
	if err != nil {
		t.Fatalf("hero-net.js not embedded: %v", err)
	}
	if !strings.Contains(string(js), "getElementById('heroNet')") {
		t.Error("embedded hero-net.js does not look up the heroNet canvas")
	}
}
