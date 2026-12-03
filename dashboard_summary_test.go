package main

import (
	"gateway42/internal/engine"
	"gateway42/internal/store"
	"strings"
	"testing"
)

func TestCompactCount(t *testing.T) {
	for _, tc := range []struct {
		n    int
		want string
	}{
		{0, "0"},
		{999, "999"},
		{1000, "1,000"},
		{4812, "4,812"},
		{99_999, "99,999"},
		{100_000, "100k"},
		{454_800, "455k"},
		{1_840_000, "1.84M"},
		{12_400_000, "12.4M"},
		{-5, "0"},
	} {
		if got := compactCount(tc.n); got != tc.want {
			t.Errorf("compactCount(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

func TestBuildDashboardSummary(t *testing.T) {
	engines := []engine.Config{{ID: 1, Name: "mac"}, {ID: 2, Name: "lab"}, {ID: 3, Name: "gpu"}}
	status := map[string]bool{"1": true, "2": true, "3": false}
	users := []store.User{{Name: "a", Status: "active"}, {Name: "b", Status: "active"}, {Name: "c", Status: "disabled"}}
	usage := &UsagePanel{
		WindowLabel: "24 hours",
		Totals:      UsageTotals{Clients: 2, Requests: 4812, InTokens: 1_210_000, OutTokens: 630_000},
	}

	s := buildDashboardSummary(engines, status, users, usage)

	if s.EnginesOnline != 2 || s.EnginesTotal != 3 {
		t.Errorf("engines = %d of %d, want 2 of 3", s.EnginesOnline, s.EnginesTotal)
	}
	if s.ActiveClients != 2 || s.TotalClients != 3 {
		t.Errorf("clients = %d of %d, want 2 of 3", s.ActiveClients, s.TotalClients)
	}
	if !s.HasUsage || s.Requests != "4,812" || s.Tokens != "1.84M" || s.InTokens != "1.21M" || s.OutTokens != "630k" {
		t.Errorf("usage figures = %+v", s)
	}
	if s.EnginesDown != 1 {
		t.Errorf("EnginesDown = %d, want 1", s.EnginesDown)
	}
	for _, want := range []string{"2 of 3 engines", "2 clients", "1.84M tokens", "24 hours"} {
		if !strings.Contains(s.Lede, want) {
			t.Errorf("lede %q is missing %q", s.Lede, want)
		}
	}
}

// A failed usage aggregate must not read as "nobody spent anything".
func TestBuildDashboardSummaryWithoutUsage(t *testing.T) {
	s := buildDashboardSummary(nil, nil, nil, nil)
	if s.HasUsage {
		t.Error("HasUsage = true with a nil usage panel")
	}
	if strings.Contains(s.Lede, "0 tokens") {
		t.Errorf("lede %q claims zero usage when usage is unknown", s.Lede)
	}
	if !strings.Contains(s.Lede, "No engines configured") {
		t.Errorf("lede %q does not say there are no engines", s.Lede)
	}
}

func TestDashboardRendersSummary(t *testing.T) {
	initTemplates()
	tmpl := tmpls["dashboard"]
	if tmpl == nil {
		t.Fatal("dashboard template not registered")
	}
	data := DashboardData{
		BaseData: BaseData{CurrentPath: "/admin/panel", CSRFToken: "tok"},
		Summary: buildDashboardSummary(
			[]engine.Config{{ID: 1, Name: "mac"}}, map[string]bool{"1": true},
			[]store.User{{Name: "a", Status: "active"}},
			&UsagePanel{WindowLabel: "24 hours", Totals: UsageTotals{Clients: 1, Requests: 12, InTokens: 900, OutTokens: 300}},
		),
	}
	var sb strings.Builder
	if err := tmpl.ExecuteTemplate(&sb, "base.html", data); err != nil {
		t.Fatalf("render: %v", err)
	}
	out := sb.String()
	for _, want := range []string{
		`class="dash-head"`,
		`Admin · dashboard`,
		`class="kpi-grid"`,
		`1 of 1`,
		`1,200`,
		`900 in · 300 out`,
		`<h1 class="page-title">`, // the header shows the eyebrow and headline
	} {
		if !strings.Contains(out, want) {
			t.Errorf("dashboard missing %q", want)
		}
	}
	// The lede stays hidden: it is commented out in dashboard.html, and
	// html/template strips comments, so it never reaches the page.
	if strings.Contains(out, `class="dash-lede"`) {
		t.Error(`dashboard renders class="dash-lede"; the header lede is hidden`)
	}
}
