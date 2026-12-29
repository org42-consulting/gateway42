package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gateway42/internal/engine"
	"gateway42/internal/host"

	"github.com/gorilla/mux"
)

// brewSim is a Mac whose oMLX came from Homebrew: what is installed, what the
// package lists offer, and what goes wrong. Every command is recorded.
type brewSim struct {
	mu            sync.Mutex
	ran           []string
	installed     string // "" = not installed with Homebrew
	latest        string
	pinned        bool
	disabled      bool
	mute          bool // brew gives no answer
	offline       bool // brew update fails
	failBuild     string
	installAnyway bool          // a failed build left the new version in place
	noop          bool          // the upgrade ends well and changes nothing
	stopped       bool          // no service runs, nothing holds the port
	foreign       bool          // a process no service started holds the port
	agent         bool          // com.omlx.serve runs it, not brew services
	hold          chan struct{} // brew update and brew upgrade wait for it
	onRestart     func()
	splash        string // the installed Splash; "" = not from Homebrew
	splashLatest  string
}

func exitCode(script string) error {
	_, err := exec.Command("sh", "-c", script).Output()
	return err
}

func (b *brewSim) set(fn func()) { b.mu.Lock(); defer b.mu.Unlock(); fn() }

func (b *brewSim) LookPath(name string) (string, error) {
	if name == "/opt/homebrew/bin/brew" {
		return name, nil
	}
	return "", errors.New("not here")
}

func (b *brewSim) Exists(p string) bool {
	return b.agent && strings.HasSuffix(p, "/com.omlx.serve.plist")
}

func (b *brewSim) Output(_ context.Context, name string, args ...string) ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	k := strings.Join(append([]string{name}, args...), " ")
	b.ran = append(b.ran, k)
	if b.mute && strings.Contains(k, "brew ") {
		return nil, context.DeadlineExceeded
	}
	switch {
	case strings.HasSuffix(k, "list --versions splash"):
		if b.splash == "" {
			return nil, exitCode("exit 1")
		}
		return []byte("splash " + b.splash + "\n"), nil
	case strings.HasSuffix(k, "info --json=v2 --formula splash"):
		return fmt.Appendf(nil, `{"formulae":[{"linked_keg":%q,"installed":[{"version":%q}]}]}`, b.splash, b.splash), nil
	case strings.HasSuffix(k, "outdated --json=v2 --formula splash"):
		if b.splashLatest == b.splash {
			return []byte(`{"formulae":[]}`), nil
		}
		return fmt.Appendf(nil, `{"formulae":[{"current_version":%q}]}`, b.splashLatest), exitCode("exit 1")
	case strings.HasSuffix(k, "list --versions omlx"):
		if b.installed == "" {
			return nil, exitCode("exit 1")
		}
		return []byte("omlx " + b.installed + "\n"), nil
	case strings.HasSuffix(k, "info --json=v2 --formula omlx"):
		return fmt.Appendf(nil, `{"formulae":[{"linked_keg":%q,"pinned":%t,"disabled":%t,"installed":[{"version":%q}]}]}`,
			b.installed, b.pinned, b.disabled, b.installed), nil
	case strings.HasSuffix(k, "outdated --json=v2 --formula omlx"):
		if b.latest == b.installed {
			return []byte(`{"formulae":[]}`), nil
		}
		return fmt.Appendf(nil, `{"formulae":[{"current_version":%q}]}`, b.latest), exitCode("exit 1")
	case strings.HasSuffix(k, "services info omlx --json"):
		run := !b.stopped && !b.foreign && !b.agent
		return fmt.Appendf(nil, `[{"service_name":"sh.brew.omlx","running":%t,"loaded":%t,"pid":4242}]`, run, run), nil
	case strings.HasPrefix(k, "launchctl print") && strings.HasSuffix(k, "/com.omlx.serve"):
		if b.agent {
			return []byte("x = {\n\tstate = running\n\tpid = 4242\n}\n"), nil
		}
		return nil, exitCode("exit 113")
	case strings.HasPrefix(k, "lsof"):
		if b.stopped {
			return nil, exitCode("exit 1")
		}
		if b.foreign {
			return []byte("p77\ncPython\n"), nil
		}
		return []byte("p4242\ncPython\n"), nil
	}
	return nil, exec.ErrNotFound
}

func (b *brewSim) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	k := strings.Join(append([]string{name}, args...), " ")
	b.mu.Lock()
	b.ran = append(b.ran, k)
	hold := b.hold
	b.mu.Unlock()
	if hold != nil && (strings.HasSuffix(k, "brew update") || strings.Contains(k, " upgrade ")) {
		<-hold
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case strings.HasSuffix(k, "brew update") && b.offline:
		return []byte("fatal: unable to access GitHub.\n"), exitCode("exit 1")
	case strings.Contains(k, " upgrade ") && b.failBuild != "":
		if b.installAnyway {
			b.installed = b.latest
		}
		return []byte(b.failBuild), exitCode("exit 1")
	case strings.HasSuffix(k, " upgrade --yes --formula splash"):
		b.splash = b.splashLatest
	case strings.Contains(k, " upgrade ") && !b.noop:
		b.installed = b.latest
	case strings.Contains(k, "services restart") || strings.Contains(k, "kickstart"):
		if b.onRestart != nil {
			b.onRestart()
		}
	}
	return nil, nil
}

// count is how many commands ran that contain part.
func (b *brewSim) count(part string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, c := range b.ran {
		if strings.Contains(c, part) {
			n++
		}
	}
	return n
}

func brewSetup(t *testing.T, b *brewSim) (*Server, *mux.Router, *atomic.Bool) {
	t.Helper()
	up := &atomic.Bool{}
	up.Store(true)
	srv := svcOMLX(t, up)
	ws, r := serviceSetup(t, srv.URL, &svcRunner{}, "")
	ws.runner = b
	// No check or update may outlive the test's database.
	t.Cleanup(func() { waitIdle(t, ws) })
	return ws, r, up
}

func waitIdle(t *testing.T, ws *Server) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		ws.svc.mu.Lock()
		busy := ws.svc.checking != 0
		for _, j := range ws.svc.jobs {
			busy = busy || j.State == "running"
		}
		ws.svc.mu.Unlock()
		if !busy {
			return
		}
	}
	t.Error("a check or an update still runs after 5 s")
}

func updatesCard(t *testing.T, r http.Handler) string {
	t.Helper()
	rec := serve(r, adminGet(t, "/admin/engines/1/updates"))
	if rec.Code != http.StatusOK {
		t.Fatalf("updates fragment: %d %s", rec.Code, rec.Body)
	}
	return rec.Body.String()
}

func mustUpdate(t *testing.T, ws *Server, id int) engineUpdate {
	t.Helper()
	u, err := ws.loadUpdate(id)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func sim() *brewSim { return &brewSim{installed: "0.8.7", latest: "0.8.8"} }

func TestCheckDue(t *testing.T) {
	now := time.Now()
	for name, c := range map[string]struct {
		u    engineUpdate
		want bool
	}{
		"never":       {engineUpdate{}, true},
		"off":         {engineUpdate{Off: true}, false},
		"23h59m ago":  {engineUpdate{TriedAt: now.Add(-24*time.Hour + time.Minute)}, false},
		"24h ago":     {engineUpdate{TriedAt: now.Add(-24 * time.Hour)}, true},
		"clock moved": {engineUpdate{TriedAt: now.Add(time.Hour)}, true},
	} {
		if got := checkDue(c.u, now); got != c.want {
			t.Errorf("%s: due %v, want %v", name, got, c.want)
		}
	}
}

func TestLookForUpdates(t *testing.T) {
	b := sim()
	ws, _, _ := brewSetup(t, b)
	now := time.Now()
	ws.lookForUpdates(t.Context(), now)
	if u := mustUpdate(t, ws, 1); u.Available != "0.8.8" || u.Installed != "0.8.7" || !u.CheckedAt.Equal(now) || !u.TriedAt.Equal(now) {
		t.Errorf("after the first look: %+v", u)
	}
	ws.lookForUpdates(t.Context(), now.Add(time.Hour))
	if n := b.count("brew update"); n != 1 {
		t.Errorf("brew update ran %d times, want 1 in 24 hours", n)
	}
	if err := ws.editUpdate(1, func(u *engineUpdate) { *u = engineUpdate{Off: true} }); err != nil {
		t.Fatal(err)
	}
	ws.lookForUpdates(t.Context(), now.Add(48*time.Hour))
	if n := b.count("brew update"); n != 1 {
		t.Error("an engine turned off was checked")
	}
	ec := engine.Config{ID: 2, Name: "far", Type: engine.TypeOMLX, BaseURL: "http://10.0.0.9:8000"}
	useEngines(t, []engine.Config{ec}, map[int]engine.Engine{2: engine.NewAdapter(ec, 1)})
	ws.engines = engineReg
	before := b.count("")
	ws.lookForUpdates(t.Context(), now.Add(48*time.Hour))
	if b.count("") != before {
		t.Error("a remote engine was looked at")
	}
}

func TestFailedCheckKeepsLastGood(t *testing.T) {
	b := sim()
	ws, r, _ := brewSetup(t, b)
	first := time.Now().Add(-25 * time.Hour)
	ws.lookForUpdates(t.Context(), first)
	b.set(func() { b.offline = true })
	now := time.Now()
	ws.lookForUpdates(t.Context(), now)
	u := mustUpdate(t, ws, 1)
	if !u.CheckedAt.Equal(first) || u.Available != "0.8.8" || u.Err == "" || !u.TriedAt.Equal(now) {
		t.Errorf("after a failed check: %+v", u)
	}
	if checkDue(u, now.Add(time.Hour)) {
		t.Error("a failed check is due again within the day")
	}
	card := updatesCard(t, r)
	if strings.Contains(card, "up to date") || !strings.Contains(card, "Couldn&#39;t check at") ||
		!strings.Contains(card, "unable to access GitHub") || !strings.Contains(card, "Last good check:") {
		t.Errorf("card: %s", card)
	}
}

// A shutdown in the middle of a check is not a failed check.
func TestCancelledCheckStoresNothing(t *testing.T) {
	b := sim()
	b.offline = true
	ws, _, _ := brewSetup(t, b)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ws.runCheck(ctx, 1, host.OMLXService, time.Now())
	if u := mustUpdate(t, ws, 1); !u.TriedAt.IsZero() {
		t.Errorf("stored %+v", u)
	}
}

func TestUpdateCardStates(t *testing.T) {
	at := time.Now()
	clock := when(at, at, time.Local)
	good := engineUpdate{TriedAt: at, CheckedAt: at, Installed: "0.8.7", Available: "0.8.8"}
	current := engineUpdate{TriedAt: at, CheckedAt: at, Installed: "0.8.7"}
	for name, c := range map[string]struct {
		change func(*brewSim)
		u      engineUpdate
		want   string
	}{
		"not brew":  {func(b *brewSim) { b.installed = "" }, engineUpdate{}, "oMLX was not installed with Homebrew, so gateway42 cannot check it for updates."},
		"no answer": {func(b *brewSim) { b.mute = true }, good, "Couldn&#39;t ask Homebrew about oMLX."},
		"never":     {func(*brewSim) {}, engineUpdate{}, "oMLX 0.8.7 · not checked yet"},
		"current":   {func(*brewSim) {}, current, "oMLX 0.8.7 · up to date · checked " + clock},
		"available": {func(*brewSim) {}, good, "oMLX 0.8.7 → 0.8.8 available · checked " + clock},
		"pinned":    {func(b *brewSim) { b.pinned = true }, good, "It is pinned in Homebrew, so it stays at this version."},
		"disabled":  {func(b *brewSim) { b.disabled = true }, good, "Homebrew has disabled this formula, so it cannot be updated."},
	} {
		t.Run(name, func(t *testing.T) {
			b := sim()
			c.change(b)
			ws, r, _ := brewSetup(t, b)
			if err := ws.editUpdate(1, func(u *engineUpdate) { *u = c.u }); err != nil {
				t.Fatal(err)
			}
			card := updatesCard(t, r)
			if !strings.Contains(card, c.want) {
				t.Errorf("want %q in %s", c.want, card)
			}
			if has := strings.Contains(card, "update-check"); has != (name != "not brew") {
				t.Errorf("Check now shown: %v", has)
			}
		})
	}
	t.Run("remote", func(t *testing.T) {
		withTestDB(t)
		withSessionStore(t)
		ec := engine.Config{ID: 1, Name: "far", Type: engine.TypeOMLX, BaseURL: "http://10.0.0.9:8000"}
		useEngines(t, []engine.Config{ec}, map[int]engine.Engine{1: engine.NewAdapter(ec, 1)})
		_, r := oneServer(t)
		if card := updatesCard(t, r); !strings.Contains(card, "This engine is not on this Mac, so gateway42 cannot check it for updates.") || strings.Contains(card, "update-check") {
			t.Errorf("card: %s", card)
		}
	})
}

func TestUpdateCardAfterTerminalUpgrade(t *testing.T) {
	b := sim()
	ws, r, _ := brewSetup(t, b)
	ws.lookForUpdates(t.Context(), time.Now())
	b.set(func() { b.installed = "0.8.8" })
	if card := updatesCard(t, r); strings.Contains(card, "available") || !strings.Contains(card, "oMLX 0.8.8 · up to date") {
		t.Errorf("card after a Terminal upgrade: %s", card)
	}
	b.set(func() { b.installed = "0.8.9" })
	if card := updatesCard(t, r); strings.Contains(card, "available") || !strings.Contains(card, "oMLX 0.8.9 · not checked yet") {
		t.Errorf("card at a version no check saw: %s", card)
	}
}

func TestUpdateCardEscapes(t *testing.T) {
	ws, r, _ := brewSetup(t, sim())
	_ = ws.editUpdate(1, func(u *engineUpdate) { u.TriedAt, u.Err = time.Now(), "<b>x</b>" })
	if card := updatesCard(t, r); strings.Contains(card, "<b>x") || !strings.Contains(card, "&lt;b&gt;x") {
		t.Errorf("card: %s", card)
	}
}

func TestUpdateDailySwitch(t *testing.T) {
	b := sim()
	ws, r, _ := brewSetup(t, b)
	daily := func(card string) bool { return strings.Contains(between(card, `id="upd-daily"`, ">"), "checked") }
	if !daily(updatesCard(t, r)) {
		t.Error("the daily check is not on by default")
	}
	post := func(on string) *httptest.ResponseRecorder {
		return serve(r, adminPost(t, "/admin/engines/1/updates/daily", url.Values{"on": {on}}))
	}
	if rec := post("false"); rec.Code != http.StatusOK {
		t.Fatalf("off: %d %s", rec.Code, rec.Body)
	}
	if again := testServer(); !mustUpdate(t, again, 1).Off {
		t.Error("off did not survive a restart")
	}
	if daily(updatesCard(t, r)) || b.count("brew update") != 0 {
		t.Error("turning it off left it on, or ran a check")
	}
	if rec := post("maybe"); rec.Code != http.StatusBadRequest {
		t.Errorf("on=maybe: %d, want 400", rec.Code)
	}
	if rec := post("true"); rec.Code != http.StatusOK {
		t.Fatalf("on: %d %s", rec.Code, rec.Body)
	}
	waitIdle(t, ws)
	if u := mustUpdate(t, ws, 1); u.Off || u.Available != "0.8.8" {
		t.Errorf("turning it on did not check: %+v", u)
	}
}

func TestUpdateCheckOneAtATime(t *testing.T) {
	b := sim()
	b.hold = make(chan struct{})
	ws, r, _ := brewSetup(t, b)
	if rec := serve(r, adminPost(t, "/admin/engines/1/updates/check", nil)); rec.Code != http.StatusAccepted {
		t.Fatalf("check: %d %s", rec.Code, rec.Body)
	}
	if card := updatesCard(t, r); !strings.Contains(card, "oMLX 0.8.7 · checking…") || !strings.Contains(card, "data-busy") {
		t.Errorf("card while checking: %s", card)
	}
	if rec := serve(r, adminPost(t, "/admin/engines/1/updates/check", nil)); rec.Code != http.StatusConflict {
		t.Errorf("second check: %d, want 409", rec.Code)
	}
	close(b.hold)
	waitIdle(t, ws)
	if card := updatesCard(t, r); strings.Contains(card, "data-busy") || !strings.Contains(card, "0.8.8 available") {
		t.Errorf("card after the check: %s", card)
	}
}

func TestUpdateRoutesGuarded(t *testing.T) {
	brewSetup(t, sim())
	router := setupRouter()
	for _, p := range []string{"check", "daily"} {
		req := requestWithSession(t, http.MethodPost, "/admin/engines/1/updates/"+p, map[interface{}]interface{}{"admin": true, csrfSessionKey: testCSRF})
		if rec := serve(router, req); rec.Code != http.StatusForbidden {
			t.Errorf("%s without token: %d, want 403", p, rec.Code)
		}
		req = requestWithSession(t, http.MethodPost, "/admin/engines/1/updates/"+p, map[interface{}]interface{}{csrfSessionKey: testCSRF})
		req.Header.Set("X-CSRF-Token", testCSRF)
		if rec := serve(router, req); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without an admin session: %d, want 401", p, rec.Code)
		}
	}
	if rec := serve(router, httptest.NewRequest(http.MethodGet, "/admin/engines/1/updates", nil)); rec.Code != http.StatusUnauthorized {
		t.Errorf("the fragment without a session: %d, want 401", rec.Code)
	}
}

func TestRemoveEngineForgetsUpdates(t *testing.T) {
	ws, _, _ := brewSetup(t, sim())
	if err := ws.engines.Save(twoEngines); err != nil {
		t.Fatal(err)
	}
	_ = ws.editUpdate(2, func(u *engineUpdate) { u.Off, u.Available = true, "0.8.8" })
	ws.handleRemoveEngine(httptest.NewRecorder(), adminPost(t, "/admin/engine-remove", url.Values{"engine_id": {"2"}}))
	if u := mustUpdate(t, ws, 2); u != (engineUpdate{}) {
		t.Errorf("after removal: %+v", u)
	}
	// A check that was running when the engine went must not bring it back.
	ws.runCheck(t.Context(), 2, host.OMLXService, time.Now())
	if u := mustUpdate(t, ws, 2); u != (engineUpdate{}) {
		t.Errorf("a late check stored %+v", u)
	}
}

// TestMaintenanceCardLoadsUpdates pins the script: it fills the block after
// the cards, polls it while busy, and its actions never reload the tab.
func TestMaintenanceCardLoadsUpdates(t *testing.T) {
	_, r := configSetup(t)
	if body := serve(r, adminGet(t, "/admin/engines/1/config")).Body.String(); !strings.Contains(body, `id="engine-updates"`) {
		t.Error("the Maintenance card has no updates block")
	}
	page := serve(r, adminGet(t, "/admin/engines/config?engine=1")).Body.String()
	for _, want := range []string{"'/updates'", "case 'update-check'", "[data-busy]", "upd-daily"} {
		if !strings.Contains(page, want) {
			t.Errorf("the script lacks %q", want)
		}
	}
}
