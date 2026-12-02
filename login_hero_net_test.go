package main

import (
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

// The dashboard carries the same animation behind its header band: the
// canvas must sit inside .dash-head, since hero-net.js sizes it to its parent.
func TestDashboardHasHeroNet(t *testing.T) {
	initTemplates()
	var sb strings.Builder
	data := DashboardData{BaseData: BaseData{CurrentPath: "/admin/panel"}}
	if err := tmpls["dashboard"].ExecuteTemplate(&sb, "base.html", data); err != nil {
		t.Fatalf("render dashboard: %v", err)
	}
	out := sb.String()
	head := strings.Index(out, `class="dash-head"`)
	canvas := strings.Index(out, `id="heroNet"`)
	if head < 0 || canvas < 0 {
		t.Fatalf("dashboard missing dash-head (%d) or heroNet canvas (%d)", head, canvas)
	}
	if end := strings.Index(out[head:], "</section>"); canvas > head+end {
		t.Error("heroNet canvas is not inside the dash-head section")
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
	js, err := staticFS.ReadFile("static/js/hero-net.js")
	if err != nil {
		t.Fatalf("hero-net.js not embedded: %v", err)
	}
	if !strings.Contains(string(js), "getElementById('heroNet')") {
		t.Error("embedded hero-net.js does not look up the heroNet canvas")
	}
}
