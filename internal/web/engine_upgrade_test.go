package web

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"gateway42/internal/engine"
	"gateway42/internal/monitor"
)

// offered is an engine whose last check found 0.8.8, as the card offers it.
func offered(t *testing.T, ws *Server) {
	t.Helper()
	if err := ws.editUpdate(1, func(u *engineUpdate) {
		u.TriedAt, u.CheckedAt, u.Installed, u.Available = time.Now(), time.Now(), "0.8.7", "0.8.8"
	}); err != nil {
		t.Fatal(err)
	}
}

// installCode asks for the update and returns the answer's status.
func installCode(t *testing.T, r http.Handler) int {
	t.Helper()
	return serve(r, adminPost(t, "/admin/engines/1/updates/install", nil)).Code
}

// upgrade runs one whole update and returns the job and the card after it.
func upgrade(t *testing.T, ws *Server, r http.Handler) (serviceJob, string) {
	t.Helper()
	offered(t, ws)
	if c := installCode(t, r); c != http.StatusAccepted {
		t.Fatalf("install: %d, want 202", c)
	}
	waitIdle(t, ws)
	j, ok := jobOf(ws, 1)
	if !ok || j.Verb != verbUpdate {
		t.Fatalf("job %+v", j)
	}
	return j, updatesCard(t, r)
}

func TestUpgradeRestarts(t *testing.T) {
	b := sim()
	ws, r, _ := brewSetup(t, b)
	j, card := upgrade(t, ws, r)
	const want = "Updated to 0.8.8. oMLX is answering."
	if j.State != "done" || !strings.Contains(card, want) {
		t.Errorf("job %+v, card %s", j, card)
	}
	if u := mustUpdate(t, ws, 1); u.Installed != "0.8.8" || u.Available != "" || !u.ResultOK {
		t.Errorf("stored %+v", u)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	up := slices.IndexFunc(b.ran, func(c string) bool { return strings.Contains(c, " upgrade --yes --formula omlx") })
	re := slices.Index(b.ran, "/opt/homebrew/bin/brew services restart omlx")
	if up < 0 || re < up {
		t.Errorf("upgrade at %d, restart at %d in %q", up, re, b.ran)
	}
}

func TestUpgradeAgentRestarts(t *testing.T) {
	b := sim()
	b.agent = true
	ws, r, _ := brewSetup(t, b)
	if j, _ := upgrade(t, ws, r); j.State != "done" {
		t.Errorf("job %+v", j)
	}
	if b.count("launchctl kickstart -k") != 1 || b.count("services restart") != 0 {
		t.Error("the launchd agent was not restarted through launchctl")
	}
}

// What an update that must not restart anything says.
func TestUpgradeWithoutRestart(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*brewSim)
		ok     bool
		want   string
	}{
		"stopped stays stopped": {func(b *brewSim) { b.stopped = true }, true, "Updated to 0.8.8. oMLX was stopped and stays stopped."},
		"run by hand":           {func(b *brewSim) { b.foreign = true }, true, "Updated to 0.8.8. No service runs oMLX, so restart it yourself to use it."},
		"build fails":           {func(b *brewSim) { b.failBuild = "Error: maturin failed" }, false, "The update failed; oMLX was not restarted. Homebrew said: Error: maturin failed"},
		"version unchanged":     {func(b *brewSim) { b.noop = true }, false, "Homebrew finished, but oMLX is still 0.8.7."},
	} {
		t.Run(name, func(t *testing.T) {
			b := sim()
			c.change(b)
			ws, r, _ := brewSetup(t, b)
			j, card := upgrade(t, ws, r)
			if (j.State == "done") != c.ok || !strings.Contains(card, c.want) {
				t.Errorf("job %+v, card %s", j, card)
			}
			if n := b.count("services restart") + b.count("kickstart"); n != 0 {
				t.Errorf("%d restarts, want none", n)
			}
		})
	}
}

func TestUpgradeNoAnswer(t *testing.T) {
	b := sim()
	ws, r, up := brewSetup(t, b)
	ws.svcWait = 100 * time.Millisecond
	b.onRestart = func() { up.Store(false) }
	j, card := upgrade(t, ws, r)
	if j.State != "failed" || !strings.Contains(card, "Updated to 0.8.8, but oMLX did not answer after the restart. Its log says why.") {
		t.Errorf("job %+v, card %s", j, card)
	}
	if u := mustUpdate(t, ws, 1); u.Installed != "0.8.8" || u.Available != "" {
		t.Errorf("stored %+v, want the new version all the same", u)
	}
}

func TestUpgradeRefused(t *testing.T) {
	for name, change := range map[string]func(*brewSim, *Server){
		"pinned":            func(b *brewSim, _ *Server) { b.pinned = true },
		"disabled":          func(b *brewSim, _ *Server) { b.disabled = true },
		"no answer":         func(b *brewSim, _ *Server) { b.mute = true },
		"nothing available": func(_ *brewSim, ws *Server) { _ = ws.editUpdate(1, func(u *engineUpdate) { u.Available = "" }) },
		"already installed": func(b *brewSim, _ *Server) { b.installed = "0.8.8" },
		"service action":    func(_ *brewSim, ws *Server) { ws.svc.busy = true },
	} {
		t.Run(name, func(t *testing.T) {
			b := sim()
			ws, r, _ := brewSetup(t, b)
			offered(t, ws)
			change(b, ws)
			if c := installCode(t, r); c != http.StatusConflict {
				t.Errorf("install: %d, want 409", c)
			}
			if b.count(" upgrade ") != 0 {
				t.Error("an upgrade ran")
			}
			if _, ok := jobOf(ws, 1); ok {
				t.Error("the refused update left a job")
			}
		})
	}
	t.Run("a check runs", func(t *testing.T) {
		b := sim()
		b.hold = make(chan struct{})
		ws, r, _ := brewSetup(t, b)
		offered(t, ws)
		serve(r, adminPost(t, "/admin/engines/1/updates/check", nil))
		if c := installCode(t, r); c != http.StatusConflict {
			t.Errorf("install: %d, want 409", c)
		}
		close(b.hold)
	})
}

func TestUpgradeBlocksServiceActions(t *testing.T) {
	b := sim()
	b.hold = make(chan struct{})
	ws, r, _ := brewSetup(t, b)
	offered(t, ws)
	if c := installCode(t, r); c != http.StatusAccepted {
		t.Fatalf("install: %d", c)
	}
	rec := serve(r, adminPost(t, "/admin/engines/1/service/restart", nil))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "oMLX is still updating") {
		t.Errorf("restart during the build: %d %s", rec.Code, rec.Body)
	}
	for _, p := range []string{"install", "check"} {
		if rec := serve(r, adminPost(t, "/admin/engines/1/updates/"+p, nil)); rec.Code != http.StatusConflict {
			t.Errorf("%s during the build: %d, want 409", p, rec.Code)
		}
	}
	const line = "Updating to 0.8.8, started "
	if card := updatesCard(t, r); !strings.Contains(card, line) || !strings.Contains(card, "data-busy") || strings.Contains(card, "update-install") {
		t.Errorf("card during the build: %s", card)
	}
	if head := serve(r, adminGet(t, "/admin/engines/1/header")).Body.String(); !strings.Contains(head, line) || strings.Contains(head, "Starting") {
		t.Errorf("header during the build: %s", head)
	}
	close(b.hold)
}

func TestOutageDuringBuildStillAlerts(t *testing.T) {
	b := sim()
	b.hold = make(chan struct{})
	ws, r, _ := brewSetup(t, b)
	ws.monitor = monitor.New(monitor.Options{Store: st, Interval: time.Second, Sources: monitor.Sources{
		Engines: func() []engine.Config {
			return []engine.Config{{ID: 1, Name: "studio", Type: engine.TypeOMLX, BaseURL: "http://127.0.0.1:1"}}
		},
		ReadEngine: func(context.Context, engine.Config) monitor.EngineReading {
			return monitor.EngineReading{State: "down"}
		},
	}})
	offered(t, ws)
	if c := installCode(t, r); c != http.StatusAccepted {
		t.Fatalf("install: %d", c)
	}
	ws.monitor.Tick(t.Context())
	if e := ws.monitor.Latest().Engines; len(e) != 1 || !e[0].StartingSince.IsZero() {
		t.Errorf("during the build the monitor has %+v, want no start", e)
	}
	close(b.hold)
}

func TestUpdateButtonOnlyWhenAllowed(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*brewSim)
		want   bool
	}{
		"available":  {func(*brewSim) {}, true},
		"pinned":     {func(b *brewSim) { b.pinned = true }, false},
		"disabled":   {func(b *brewSim) { b.disabled = true }, false},
		"up to date": {func(b *brewSim) { b.installed = "0.8.8" }, false},
	} {
		b := sim()
		c.change(b)
		ws, r, _ := brewSetup(t, b)
		offered(t, ws)
		card := updatesCard(t, r)
		if got := strings.Contains(card, `data-cact="update-install"`); got != c.want {
			t.Errorf("%s: button %v, want %v", name, got, c.want)
		}
		if c.want && (!strings.Contains(card, `data-confirm="Update and restart?"`) || !strings.Contains(card, "running requests are cut off")) {
			t.Errorf("the button does not say what it takes away: %s", card)
		}
	}
}

// The outcome stays in the card until the next good check.
func TestUpgradeResultGoesWithTheNextCheck(t *testing.T) {
	b := sim()
	b.failBuild = "Error: no"
	ws, r, _ := brewSetup(t, b)
	upgrade(t, ws, r)
	ws.lookForUpdates(t.Context(), time.Now().Add(25*time.Hour))
	if card := updatesCard(t, r); strings.Contains(card, "The update failed") || !strings.Contains(card, "0.8.8 available") {
		t.Errorf("card after the next check: %s", card)
	}
}

func TestUpgradeGuarded(t *testing.T) {
	brewSetup(t, sim())
	router := setupRouter()
	const p = "/admin/engines/1/updates/install"
	if rec := serve(router, requestWithSession(t, http.MethodPost, p, map[interface{}]interface{}{"admin": true, csrfSessionKey: testCSRF})); rec.Code != http.StatusForbidden {
		t.Errorf("without token: %d, want 403", rec.Code)
	}
	req := requestWithSession(t, http.MethodPost, p, map[interface{}]interface{}{csrfSessionKey: testCSRF})
	req.Header.Set("X-CSRF-Token", testCSRF)
	if rec := serve(router, req); rec.Code != http.StatusUnauthorized {
		t.Errorf("without an admin session: %d, want 401", rec.Code)
	}
}

// Homebrew also fails when the new version is in place but a later step, such
// as the formula's post-install, went wrong.
func TestUpgradeInstalledDespiteError(t *testing.T) {
	b := sim()
	b.failBuild, b.installAnyway = "Error: post-install step failed", true
	ws, r, _ := brewSetup(t, b)
	j, card := upgrade(t, ws, r)
	const want = "0.8.8 is installed, but Homebrew reported a problem. oMLX was not restarted and will use 0.8.8 at its next start. Homebrew said: Error: post-install step failed"
	if j.State != "failed" || !strings.Contains(card, want) || strings.Contains(card, "The update failed") {
		t.Errorf("job %+v, card %s", j, card)
	}
	if u := mustUpdate(t, ws, 1); u.Installed != "0.8.8" || u.Available != "" {
		t.Errorf("stored %+v, want the version that is installed", u)
	}
	if b.count("services restart") != 0 {
		t.Error("restarted into a version Homebrew had a problem with")
	}
}

// The old process may still answer a check while the restart command runs.
// The slow start after it is the admin's, not an outage.
func TestUpgradeRestartIsNotAnOutage(t *testing.T) {
	b := sim()
	ws, r, up := brewSetup(t, b)
	ws.monitor = monitor.New(monitor.Options{Store: st, Interval: time.Second, Sources: monitor.Sources{
		Engines: func() []engine.Config {
			return []engine.Config{{ID: 1, Name: "studio", Type: engine.TypeOMLX, BaseURL: "http://127.0.0.1:1"}}
		},
		ReadEngine: func(context.Context, engine.Config) monitor.EngineReading {
			if up.Load() {
				return monitor.EngineReading{State: "running"}
			}
			return monitor.EngineReading{State: "down"}
		},
	}})
	b.onRestart = func() {
		ws.monitor.Tick(context.Background())
		up.Store(false)
	}
	offered(t, ws)
	if c := installCode(t, r); c != http.StatusAccepted {
		t.Fatalf("install: %d", c)
	}
	for end := time.Now().Add(2 * time.Second); up.Load() && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond) // the command is over; the job waits for an answer
	for range 3 {
		ws.monitor.Tick(t.Context())
	}
	for _, e := range ws.monitor.Latest().Open {
		if e.Key == "engine-down" {
			t.Errorf("a planned restart raised %+v", e)
		}
	}
	up.Store(true)
	waitIdle(t, ws)
}

// The page looks every 3 seconds; that must not start Homebrew beside a build.
func TestCardDoesNotAskHomebrewDuringBuild(t *testing.T) {
	b := sim()
	b.hold = make(chan struct{})
	ws, r, _ := brewSetup(t, b)
	offered(t, ws)
	if c := installCode(t, r); c != http.StatusAccepted {
		t.Fatalf("install: %d", c)
	}
	for end := time.Now().Add(2 * time.Second); b.count(" upgrade ") == 0 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	before := b.count("")
	if card := updatesCard(t, r); !strings.Contains(card, "Updating to 0.8.8") {
		t.Errorf("card: %s", card)
	}
	if n := b.count("") - before; n != 0 {
		t.Errorf("the card ran %d commands during the build, want none", n)
	}
	close(b.hold)
}
