package web

import (
	"context"
	"gateway42/internal/engine"
	"gateway42/internal/host"
	"gateway42/internal/omlx"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/mux"
)

const mfluxHealth = `{"status":"ok","version":"0.9.3","model_loaded":true,"available":["flux2-klein-4b","flux2-klein-9b"],
	"model":{"name":"flux2-klein-4b","label":"FLUX.2-klein-4B","quantize":4,"default_steps":4,"supports_mask":true},
	"vlm":{"enabled":false,"worker_attached":false,"model_loaded":false},
	"memory":{"active_bytes":4000000000,"cache_bytes":300000000,"peak_bytes":9100000000}}`

// fakeMflux is an mfluxible whose /health answers while up is true.
func fakeMflux(t *testing.T, up *atomic.Bool) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if !up.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(mfluxHealth))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// mfluxMac is this Mac with the installer's mfluxible agent and no Homebrew:
// launchctl knows nl.org42.mfluxible until a bootout has been asked about
// lag times; a bootstrap or kickstart brings it (and the fake) back.
type mfluxMac struct {
	mu               sync.Mutex
	lag              int
	loaded           bool
	prints           int // since the last bootout
	booted           bool
	ran              []string
	foundAtBootstrap bool
	up               *atomic.Bool
	logPath          string
	runs, lastExit   int
	upAfter          time.Duration // a start answers this long after the command
}

func (*mfluxMac) LookPath(string) (string, error) { return "", exec.ErrNotFound }
func (*mfluxMac) Exists(p string) bool            { return strings.HasSuffix(p, "/nl.org42.mfluxible.plist") }

func (m *mfluxMac) Output(_ context.Context, name string, args ...string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := strings.Join(append([]string{name}, args...), " ")
	switch {
	case strings.HasPrefix(k, "lsof"):
		if m.up.Load() {
			return []byte("p501\ncPython\n"), nil
		}
		return exec.Command("sh", "-c", "exit 1").Output()
	case k == "launchctl print "+host.GUIDomain()+"/nl.org42.mfluxible":
		if m.booted {
			if m.prints++; m.prints > m.lag {
				m.loaded = false
			}
		}
		if !m.loaded {
			return exec.Command("sh", "-c", "exit 113").Output()
		}
		return []byte("gui/501/nl.org42.mfluxible = {\n\tstate = running\n\tpid = 501\n\tstderr path = " + m.logPath +
			"\n\truns = " + strconv.Itoa(m.runs) + "\n\tlast exit code = " + strconv.Itoa(m.lastExit) + "\n}\n"), nil
	case strings.HasPrefix(k, "launchctl print"):
		return exec.Command("sh", "-c", "exit 113").Output()
	}
	return nil, exec.ErrNotFound
}

func (m *mfluxMac) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ran = append(m.ran, strings.Join(append([]string{name}, args...), " "))
	switch args[0] {
	case "bootout":
		m.booted, m.prints = true, 0
		m.up.Store(false)
	case "bootstrap":
		m.foundAtBootstrap = m.loaded
		m.loaded, m.booted = true, false
		m.comeUp()
	case "kickstart":
		m.comeUp()
	}
	return nil, nil
}

func (m *mfluxMac) comeUp() {
	if m.upAfter <= 0 {
		m.up.Store(true)
		return
	}
	time.AfterFunc(m.upAfter, func() { m.up.Store(true) })
}

func (m *mfluxMac) commands() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.ran...)
}

// mfluxSetup serves a local mfluxible engine (ID 3) with the fake Mac.
func mfluxSetup(t *testing.T, mac *mfluxMac) (*Server, *mux.Router, *atomic.Bool) {
	t.Helper()
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	up := mac.up
	srv := fakeMflux(t, up)
	ec := engine.Config{ID: 3, Name: "mfluxible", Type: engine.TypeMfluxible, BaseURL: srv.URL + "/v1"}
	useEngines(t, []engine.Config{ec}, map[int]engine.Engine{3: engine.NewAdapter(ec, 2)})
	ws, r := oneServer(t)
	ws.runner, ws.svcWait, ws.svcTick = mac, 2*time.Second, 10*time.Millisecond
	return ws, r, up
}

func newMfluxMac(lag int) *mfluxMac {
	var up atomic.Bool
	up.Store(true)
	return &mfluxMac{lag: lag, loaded: true, up: &up, runs: 1, lastExit: 0}
}

func TestMfluxibleServiceTab(t *testing.T) {
	mac := newMfluxMac(1)
	dir := t.TempDir()
	mac.logPath = filepath.Join(dir, "mfluxible.log")
	if err := os.WriteFile(mac.logPath, []byte(strings.Join([]string{
		`INFO:     Started server process [501]`,
		`INFO:     127.0.0.1:50000 - "GET /health HTTP/1.1" 200 OK`,
		`INFO:     127.0.0.1:50001 - "GET /v1/models HTTP/1.1" 200 OK`,
		`INFO:     127.0.0.1:50005 - "POST /v1/images/generations HTTP/1.1" 200 OK`,
	}, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, r, _ := mfluxSetup(t, mac)
	page := serve(r, adminGet(t, "/admin/engines/service?engine=3")).Body.String()
	if !strings.Contains(page, `aria-current="page">Host &amp; logs`) {
		t.Error("a local mfluxible has no Host & logs tab")
	}
	status := serve(r, adminGet(t, "/admin/engines/3/service")).Body.String()
	for _, want := range []string{"launchd agent", "nl.org42.mfluxible", "running, pid 501", mac.logPath} {
		if !strings.Contains(status, want) {
			t.Errorf("status lacks %q:\n%s", want, status)
		}
	}
	if strings.Contains(status, "Homebrew") || strings.Contains(status, "oMLX") {
		t.Errorf("status speaks of oMLX or Homebrew:\n%s", status)
	}
	log := serve(r, adminGet(t, "/admin/engines/3/service/log")).Body.String()
	if !strings.Contains(log, "POST /v1/images/generations") || strings.Contains(log, "GET /health") ||
		!strings.Contains(log, "2 status checks left out.") {
		t.Errorf("log:\n%s", log)
	}
}

func TestMfluxibleStopWaitsForLaunchd(t *testing.T) {
	mac := newMfluxMac(3)
	_, r, _ := mfluxSetup(t, mac)
	rec := serve(r, adminPost(t, "/admin/engines/3/service/stop", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "mfluxible stopped. It stays down until it is started again.") {
		t.Fatalf("stop: %d %s", rec.Code, rec.Body)
	}
	if c := mac.commands(); len(c) != 1 || c[0] != "launchctl bootout "+host.GUIDomain()+"/nl.org42.mfluxible" {
		t.Errorf("ran %q", c)
	}
	rec = serve(r, adminPost(t, "/admin/engines/3/service/start", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "mfluxible is answering") {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	c := mac.commands()
	if len(c) != 2 || !strings.HasPrefix(c[1], "launchctl bootstrap "+host.GUIDomain()+" ") ||
		!strings.HasSuffix(c[1], "/Library/LaunchAgents/nl.org42.mfluxible.plist") {
		t.Errorf("ran %q", c)
	}
	if mac.foundAtBootstrap {
		t.Error("bootstrapped while launchd still knew the agent")
	}
}

func TestStopCostOfImages(t *testing.T) {
	agent := &host.Supervisor{Kind: "launchd"}
	running := omlx.Overview{Kind: omlx.KindImage, State: omlx.StateRunning, FetchedAt: time.Now(), EngineName: "mfluxible",
		MemUsed: 4300000000, Models: []omlx.LoadedModel{{ID: "flux2-klein-4b"}},
		Image: &omlx.ImageInfo{ModelLoaded: true, Model: &omlx.ImageModel{Name: "flux2-klein-4b", Label: "FLUX.2-klein-4B"}}}
	unknownMem := running
	unknownMem.MemUsed = -1
	down := omlx.Overview{Kind: omlx.KindImage, State: omlx.StateDown, FetchedAt: time.Now(), EngineName: "mfluxible"}
	for name, c := range map[string]struct {
		o    omlx.Overview
		verb string
		want []string
	}{
		"stop": {running, "stop", []string{"Image requests fail until mfluxible is started again. A render that is running now fails.",
			"FLUX.2-klein-4B leaves memory (4.3 GB).", agentStays}},
		"restart": {running, "restart", []string{"Image requests fail while mfluxible restarts. A render that is running now fails.",
			"FLUX.2-klein-4B leaves memory (4.3 GB).", "It starts again by itself. Images work again once the model has loaded."}},
		"memory not reported": {unknownMem, "stop", []string{"Image requests fail until mfluxible is started again. A render that is running now fails.", agentStays}},
		"not answering":       {down, "stop", []string{"mfluxible does not answer, so what it is doing now is not known.", agentStays}},
	} {
		if got := stopCost(c.o, agent, c.verb); strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("%s:\n got %q\nwant %q", name, got, c.want)
		}
	}
}

// TestMfluxibleLogWithoutLaunchdPath: when launchd names no log, the log is
// the one the kind names, under the home folder.
func TestMfluxibleLogWithoutLaunchdPath(t *testing.T) {
	mac := newMfluxMac(1) // logPath "": launchctl print names none
	ws, r, _ := mfluxSetup(t, mac)
	ws.home = t.TempDir()
	p := filepath.Join(ws.home, "Library", "Logs", "mfluxible.log")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("ERROR:    Exception in ASGI application\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	log := serve(r, adminGet(t, "/admin/engines/3/service/log")).Body.String()
	if !strings.Contains(log, p) || !strings.Contains(log, "Exception in ASGI application") {
		t.Errorf("log:\n%s", log)
	}
}

func TestMfluxibleHeaderNamesIt(t *testing.T) {
	_, r, _ := mfluxSetup(t, newMfluxMac(1))
	head := serve(r, adminGet(t, "/admin/engines/3/header")).Body.String()
	for _, want := range []string{`title="Stop mfluxible"`, `title="Restart mfluxible"`, "<p>Stop mfluxible?</p>",
		"<p>Restart mfluxible?</p>", "mfluxible is already answering",
		"Image requests fail until mfluxible is started again."} {
		if !strings.Contains(head, want) {
			t.Errorf("header lacks %q", want)
		}
	}
	if strings.Contains(head, "oMLX") {
		t.Errorf("header speaks of oMLX:\n%s", head)
	}
}

func TestTwoMfluxibleAgentsInTheHeader(t *testing.T) {
	v := HeaderView{Local: true, Svc: ServiceView{Spec: host.MfluxibleService, Svc: host.Service{
		Agent: host.Supervisor{Kind: "launchd", Label: "nl.org42.mfluxible", Loaded: true},
		Extra: []host.Supervisor{{Kind: "launchd", Label: "com.mfluxible.serve", Loaded: true}}}}}
	initTemplates()
	var b strings.Builder
	if err := tmpls["engines"].ExecuteTemplate(&b, "engine-head", &v); err != nil {
		t.Fatal(err)
	}
	if want := "Both nl.org42.mfluxible and com.mfluxible.serve are loaded: they fight over the port."; !strings.Contains(b.String(), want) {
		t.Errorf("header lacks %q:\n%s", want, b.String())
	}
}
