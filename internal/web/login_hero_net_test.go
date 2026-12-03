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

// The dashboard carries the same animation as the login page, in the lower
// right of the screen. hero-net.js sizes the canvas to its parent and centres
// the network low and right within it, so the parent must be the fixed,
// screen-sized .hero-backdrop — outside .app-shell, not inside the header.
func TestDashboardHasHeroNet(t *testing.T) {
	initTemplates()
	var sb strings.Builder
	data := DashboardData{BaseData: BaseData{CurrentPath: "/admin/panel"}}
	if err := tmpls["dashboard"].ExecuteTemplate(&sb, "base.html", data); err != nil {
		t.Fatalf("render dashboard: %v", err)
	}
	out := sb.String()
	backdrop := strings.Index(out, `<div class="hero-backdrop" aria-hidden="true"><canvas class="hero-net" id="heroNet"></canvas></div>`)
	shell := strings.Index(out, `class="app-shell"`)
	if backdrop < 0 {
		t.Fatal("dashboard missing the heroNet canvas as the only child of .hero-backdrop")
	}
	if shell < 0 || backdrop > shell {
		t.Error(".hero-backdrop must come before .app-shell, directly in body")
	}
	if strings.Count(out, `id="heroNet"`) != 1 {
		t.Error("dashboard must have exactly one heroNet canvas")
	}
	if !strings.Contains(out, `src="/static/js/hero-net.js"`) {
		t.Error("dashboard does not load hero-net.js")
	}
	assertHeroNetEmbedded(t)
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
