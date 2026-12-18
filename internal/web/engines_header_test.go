package web

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"gateway42/internal/monitor"
	"gateway42/internal/omlx"
)

// svcButton returns the opening tag of the header's service button for verb.
func svcButton(t *testing.T, body, verb string) string {
	t.Helper()
	tag := regexp.MustCompile(`<button[^>]*data-svc="` + verb + `"[^>]*>`).FindString(body)
	if tag == "" {
		t.Fatalf("no %s button in %s", verb, body)
	}
	return tag
}

func TestEngineHeaderLocalRunning(t *testing.T) {
	srv := newLiveOMLX(t)
	_, r := serviceSetup(t, srv.URL, &svcRunner{}, "")
	rec := serve(r, adminGet(t, "/admin/engines/1/header"))
	body := rec.Body.String()
	if rec.Code != 200 {
		t.Fatalf("header: %d %s", rec.Code, body)
	}
	for _, want := range []string{"Running", "v0.7.3", "up 3d 4h", "Homebrew service",
		`data-list-engine="1" data-state="running">Running</span>`} {
		if !strings.Contains(body, want) {
			t.Errorf("header lacks %q", want)
		}
	}
	// Icon-only buttons: the name is for screen readers and the confirmation.
	for verb, name := range map[string]string{"start": "Start", "restart": "Restart", "stop": "Stop"} {
		if tag := svcButton(t, body, verb); !strings.Contains(tag, `aria-label="`+name+`"`) || !strings.Contains(tag, `title="`) {
			t.Errorf("%s button has no name or tooltip: %s", verb, tag)
		}
	}
	if !strings.Contains(svcButton(t, body, "start"), "disabled") {
		t.Error("Start is enabled while oMLX answers")
	}
	for _, verb := range []string{"restart", "stop"} {
		if tag := svcButton(t, body, verb); strings.Contains(tag, "disabled") {
			t.Errorf("%s disabled while running: %s", verb, tag)
		}
	}
}

// TestEngineHeaderDownKeepsRestart: a loaded oMLX that does not answer can be
// started, and still restarted or stopped (a hung server needs exactly that).
func TestEngineHeaderDownKeepsRestart(t *testing.T) {
	var up atomic.Bool // down
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, "")
	body := serve(r, adminGet(t, "/admin/engines/1/header")).Body.String()
	if !strings.Contains(body, "Not answering") || !strings.Contains(body, `data-list-engine="1" data-state="down">Not answering</span>`) {
		t.Errorf("down header: %s", body)
	}
	for _, verb := range []string{"start", "restart", "stop"} {
		if tag := svcButton(t, body, verb); strings.Contains(tag, "disabled") {
			t.Errorf("%s disabled while down: %s", verb, tag)
		}
	}
}

func TestEngineHeaderRemoteHasNoControls(t *testing.T) {
	f := &svcRunner{}
	_, r := serviceSetup(t, "http://192.168.1.20:8000", f, "")
	rec := serve(r, adminGet(t, "/admin/engines/1/header"))
	body := rec.Body.String()
	if rec.Code != 200 || strings.Contains(body, "data-svc") || strings.Contains(body, "Homebrew") {
		t.Errorf("remote header: %d %s", rec.Code, body)
	}
}

func TestEngineHeaderGuards(t *testing.T) {
	var up atomic.Bool
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, "")
	if rec := serve(r, adminGet(t, "/admin/engines/9/header")); rec.Code != 404 {
		t.Errorf("unknown engine: %d, want 404", rec.Code)
	}
	req, _ := http.NewRequest(http.MethodGet, "/admin/engines/1/header", nil)
	if rec := serve(r, req); rec.Code != 401 {
		t.Errorf("no session: %d, want 401", rec.Code)
	}
}

func TestEngineHeaderOnEveryTab(t *testing.T) {
	var up atomic.Bool
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, "")
	for _, p := range []string{"/admin/engines", "/admin/engines/models", "/admin/engines/usage", "/admin/engines/config", "/admin/engines/service"} {
		page := serve(r, adminGet(t, p+"?engine=1")).Body.String()
		if !strings.Contains(page, `id="eng-head" data-engine-id="1"`) {
			t.Errorf("%s: no engine header", p)
		}
		if !strings.Contains(page, `>Host &amp; logs</a>`) {
			t.Errorf("%s: no Host & logs tab", p)
		}
	}
}

func TestServiceLogLevelCounts(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "server.log")
	os.WriteFile(logPath, []byte(`2026-12-03 18:00:00,001 - omlx.server - DEBUG - tick
2026-12-03 18:00:00,002 - omlx.server - INFO - started
2026-12-03 18:00:01,003 - omlx.server - WARNING - slow disk
2026-12-03 18:00:02,004 - omlx.engine - ERROR - load failed on disk
`), 0o600)
	var up atomic.Bool
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, logPath)
	body := serve(r, adminGet(t, "/admin/engines/1/service/log?level=warning")).Body.String()
	for _, want := range []string{
		`data-level="debug" aria-pressed="false">All<span>4</span>`,
		`data-level="info" aria-pressed="false">Info and up<span>3</span>`,
		`data-level="warning" aria-pressed="true">Warnings and up<span>2</span>`,
		`data-level="error" aria-pressed="false">Errors<span>1</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("levels lack %s in %s", want, body)
		}
	}
	// The counts follow the search: "disk" matches the warning and the error.
	body = serve(r, adminGet(t, "/admin/engines/1/service/log?q=disk")).Body.String()
	if !strings.Contains(body, `All<span>2</span>`) || !strings.Contains(body, `Errors<span>1</span>`) ||
		!strings.Contains(body, `data-level="info" aria-pressed="true"`) {
		t.Errorf("counts with a search: %s", body)
	}
}

func TestServiceSupervisorCopyButtons(t *testing.T) {
	var up atomic.Bool
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, "")
	body := serve(r, adminGet(t, "/admin/engines/1/service")).Body.String()
	for _, p := range []string{"/Users/u/Library/LaunchAgents/sh.brew.omlx.plist", "omlx serve", "/opt/homebrew/var/log/omlx.log"} {
		if !strings.Contains(body, `data-copy="`+p+`"`) {
			t.Errorf("no copy button for %s", p)
		}
	}
	if strings.Contains(body, "data-svc") {
		t.Error("the supervisor card still carries the service buttons; they live in the header")
	}
}

// TestChipAgreesWithLiveReading: the selected engine's chip never contradicts
// the header's live reading, but keeps words that say more about a down engine.
func TestChipAgreesWithLiveReading(t *testing.T) {
	run, auth, down := omlx.StateRunning, omlx.StateAuth, omlx.StateDown
	for _, c := range []struct {
		chip       ChipState
		live       omlx.State
		state, brf string
	}{
		{ChipState{1, "running", "Running · 2 models · 38.0 GiB"}, run, "running", "Running · 2 models · 38.0 GiB"},
		{ChipState{1, "running", "Running · 2 models · 38.0 GiB"}, down, "down", "Not answering"},
		{ChipState{1, "unknown", "Checking…"}, down, "down", "Not answering"},
		{ChipState{1, "down", "Not answering since 10:02"}, down, "down", "Not answering since 10:02"},
		{ChipState{1, "stopped", "Stopped by the admin"}, down, "stopped", "Stopped by the admin"},
		{ChipState{1, "starting", "Starting since 10:02"}, down, "starting", "Starting since 10:02"},
		{ChipState{1, "down", "Not answering since 10:02"}, run, "running", "Running"},
		{ChipState{1, "unknown", "Checking…"}, run, "running", "Running"},
		{ChipState{1, "running", "Running"}, auth, "auth", "Key rejected"},
		{ChipState{1, "auth", "Key rejected"}, auth, "auth", "Key rejected"},
	} {
		if got := c.chip.agreeWith(c.live); got.State != c.state || got.Brief != c.brf || got.ID != 1 {
			t.Errorf("%+v live %s: %+v, want %s %q", c.chip, c.live, got, c.state, c.brf)
		}
	}
}

func TestChipForUnreadEngine(t *testing.T) {
	if got := chipFor(map[int]EngineCard{}, 3); got != (ChipState{3, "unknown", "Checking…"}) {
		t.Errorf("unread engine: %+v", got)
	}
}

// TestEngineHeaderCarriesEveryBrief: the header refresh sends every engine's
// state and status line as the monitor's last check read them.
func TestEngineHeaderCarriesEveryBrief(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withLiveEngines(t, newLiveOMLX(t))
	ws, r := oneServer(t)
	ws.runner = &svcRunner{}
	b := newMonBox()
	b.cfgs = engineReg.Configs()
	b.readings = map[int]monitor.EngineReading{
		1: {State: "running", Models: 2, MemUsed: 38 * gib, MemCeiling: 96 * gib, Pressure: "ok"},
		2: {State: "down", Active: -1, Waiting: -1, MemUsed: -1, MemCeiling: -1, Models: -1},
	}
	m := b.monitor()
	ws.monitor = m
	b.tick(m, 1)
	body := serve(r, adminGet(t, "/admin/engines/1/header")).Body.String()
	for _, want := range []string{
		`data-list-engine="1" data-state="running">Running · 2 models · 38.0 GiB</span>`,
		`data-list-engine="2" data-state="down">Not answering since `,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("header lacks %s: %s", want, body)
		}
	}
}
