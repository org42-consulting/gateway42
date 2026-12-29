package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// Splash is a formula of its own that oMLX runs by itself: it is checked and
// updated beside oMLX, in the same card.

const splashButton = `data-package="splash"`

func splashSim() *brewSim {
	return &brewSim{installed: "0.8.7", latest: "0.8.7", splash: "1.9.0", splashLatest: "1.9.1"}
}

func splashUpdate(t *testing.T, ws *Server) engineUpdate {
	t.Helper()
	u, err := ws.loadUpdateOf(1, "splash")
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func installPackage(t *testing.T, r http.Handler, pkg string) int {
	t.Helper()
	return serve(r, adminPost(t, "/admin/engines/1/updates/install", url.Values{"package": {pkg}})).Code
}

func TestSplashCheckedWithOMLX(t *testing.T) {
	b := splashSim()
	ws, r, _ := brewSetup(t, b)
	if card := updatesCard(t, r); !strings.Contains(card, "Splash 1.9.0 · not checked yet") {
		t.Errorf("before a check: %s", card)
	}
	ws.lookForUpdates(t.Context(), time.Now())
	if n := b.count("brew update"); n != 1 {
		t.Errorf("brew update ran %d times, want 1 for both", n)
	}
	card := updatesCard(t, r)
	if !strings.Contains(card, "oMLX 0.8.7 · up to date") || !strings.Contains(card, "Splash 1.9.0 → 1.9.1 available") ||
		strings.Count(card, `data-cact="update-install"`) != 1 || !strings.Contains(card, splashButton) || !strings.Contains(card, "oMLX is not restarted") {
		t.Errorf("card: %s", card)
	}
	b.set(func() { b.splashLatest = "1.9.0" })
	ws.lookForUpdates(t.Context(), time.Now().Add(25*time.Hour))
	if card := updatesCard(t, r); !strings.Contains(card, "Splash 1.9.0 · up to date") {
		t.Errorf("card when current: %s", card)
	}
	// Without the lists, "up to date" is not known of either.
	b.set(func() { b.offline = true })
	ws.lookForUpdates(t.Context(), time.Now().Add(50*time.Hour))
	if card := updatesCard(t, r); strings.Contains(card, "up to date") || !strings.Contains(card, "Splash 1.9.0") || strings.Count(card, "check at") != 1 {
		t.Errorf("card after a failed check: %s", card)
	}
}

func TestNoSplashFromHomebrew(t *testing.T) {
	b := sim()
	ws, r, _ := brewSetup(t, b)
	ws.lookForUpdates(t.Context(), time.Now())
	if card := updatesCard(t, r); strings.Contains(card, "Splash") {
		t.Errorf("card: %s", card)
	}
	if u := splashUpdate(t, ws); u != (engineUpdate{}) {
		t.Errorf("stored %+v", u)
	}
}

func TestSplashUpgradeRestartsNothing(t *testing.T) {
	b := splashSim()
	b.latest = "0.8.8" // oMLX has one too: it must stay
	b.hold = make(chan struct{})
	ws, r, _ := brewSetup(t, b)
	go close(b.hold)
	ws.lookForUpdates(t.Context(), time.Now())
	hold := make(chan struct{})
	b.set(func() { b.hold = hold })
	if c := installPackage(t, r, "splash"); c != http.StatusAccepted {
		t.Fatalf("install: %d", c)
	}
	const line = "Updating Splash to 1.9.1, started "
	if card := updatesCard(t, r); !strings.Contains(card, line) || !strings.Contains(card, "data-busy") || strings.Contains(card, "until the restart") {
		t.Errorf("card during the update: %s", card)
	}
	if head := serve(r, adminGet(t, "/admin/engines/1/header")).Body.String(); !strings.Contains(head, line) {
		t.Errorf("header during the update: %s", head)
	}
	if rec := serve(r, adminPost(t, "/admin/engines/1/service/restart", nil)); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Splash is still updating") {
		t.Errorf("restart during the update: %d %s", rec.Code, rec.Body)
	}
	close(hold)
	waitIdle(t, ws)
	card := updatesCard(t, r)
	if !strings.Contains(card, "Updated to 1.9.1. Models that Splash already serves use it from their next load.") ||
		!strings.Contains(card, "Splash 1.9.1 · up to date") || !strings.Contains(card, "oMLX 0.8.7 → 0.8.8 available") || strings.Contains(card, splashButton) {
		t.Errorf("card after: %s", card)
	}
	if b.count("upgrade --yes --formula omlx") != 0 || b.count("services restart") != 0 || b.count("kickstart") != 0 {
		t.Error("updating Splash touched oMLX")
	}
}

func TestSplashUpgradeFails(t *testing.T) {
	b := splashSim()
	b.failBuild = "Error: no bottle"
	ws, r, _ := brewSetup(t, b)
	ws.lookForUpdates(t.Context(), time.Now())
	if c := installPackage(t, r, "splash"); c != http.StatusAccepted {
		t.Fatalf("install: %d", c)
	}
	waitIdle(t, ws)
	if card := updatesCard(t, r); !strings.Contains(card, "The update failed. Homebrew said: Error: no bottle") || !strings.Contains(card, splashButton) {
		t.Errorf("card: %s", card)
	}
	if u := mustUpdate(t, ws, 1); u.Result != "" {
		t.Errorf("Splash's failure is stored as oMLX's: %+v", u)
	}
}

// The form names a package; only the engine's own helpers are accepted.
func TestUpgradeUnknownPackage(t *testing.T) {
	b := splashSim()
	ws, r, _ := brewSetup(t, b)
	ws.lookForUpdates(t.Context(), time.Now())
	for _, pkg := range []string{"wget", "--force", "omlx"} {
		if c := installPackage(t, r, pkg); c != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", pkg, c)
		}
	}
	if b.count(" upgrade ") != 0 {
		t.Error("an upgrade ran")
	}
}

func TestForgetUpdateDropsHelpers(t *testing.T) {
	ws, _, _ := brewSetup(t, splashSim())
	ws.lookForUpdates(t.Context(), time.Now())
	ws.forgetUpdate(1)
	if u := splashUpdate(t, ws); u != (engineUpdate{}) {
		t.Errorf("stored %+v after the engine was removed", u)
	}
}
