package web

import (
	"context"
	"encoding/json"
	"fmt"
	"gateway42/internal/engine"
	"gateway42/internal/host"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/mux"
)

const switchConfig = `model = "flux2-klein-4b"
quantize = 4
host = "127.0.0.1"
port = 8420
`

// switchMac is this Mac with the installer's mfluxible agent: a restart
// (kickstart) starts whatever config.toml names, and a model in broken
// crash-loops instead (launchd starts it again on every look).
type switchMac struct {
	mu       sync.Mutex
	cfg      string // the config.toml the agent reads
	model    string // what mfluxible runs
	up       bool
	crashing bool
	broken   map[string]bool
	slow     map[string]bool // a start of one of these answers only when the test says
	runs     int
	ran      []string
	env      string // plutil's EnvironmentVariables; "" = none
}

func (*switchMac) LookPath(string) (string, error) { return "", exec.ErrNotFound }
func (*switchMac) Exists(p string) bool            { return strings.HasSuffix(p, "/nl.org42.mfluxible.plist") }

func (m *switchMac) Output(_ context.Context, name string, args ...string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := strings.Join(append([]string{name}, args...), " ")
	switch {
	case name == "plutil":
		if m.env == "" {
			return exec.Command("sh", "-c", "exit 1").Output()
		}
		return []byte(m.env), nil
	case strings.HasPrefix(k, "lsof"):
		if m.up {
			return []byte(fmt.Sprintf("p%d\ncPython\n", 500+m.runs)), nil
		}
		return exec.Command("sh", "-c", "exit 1").Output()
	case k == "launchctl print "+host.GUIDomain()+"/nl.org42.mfluxible":
		exit := 0
		if m.crashing {
			m.runs++ // KeepAlive started it again, and it died again
			exit = 1
		}
		return []byte(fmt.Sprintf("gui/501/nl.org42.mfluxible = {\n\tstate = running\n\tpid = %d\n\truns = %d\n\tlast exit code = %d\n}\n",
			500+m.runs, m.runs, exit)), nil
	case strings.HasPrefix(k, "launchctl print"):
		return exec.Command("sh", "-c", "exit 113").Output()
	}
	return nil, exec.ErrNotFound
}

var modelLine = regexp.MustCompile(`(?m)^\s*model\s*=\s*["']([^"']+)["']`)

func (m *switchMac) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ran = append(m.ran, strings.Join(append([]string{name}, args...), " "))
	if len(args) > 0 && args[0] == "kickstart" {
		b, _ := os.ReadFile(m.cfg)
		want := ""
		if mm := modelLine.FindSubmatch(b); mm != nil {
			want = string(mm[1])
		}
		m.runs++
		m.crashing = m.broken[want]
		m.up = !m.crashing && !m.slow[want]
		if m.up {
			m.model = want
		}
	}
	return nil, nil
}

func (m *switchMac) kickstarts() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, c := range m.ran {
		if strings.HasPrefix(c, "launchctl kickstart -k ") {
			n++
		}
	}
	return n
}

func (m *switchMac) commands() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.ran...)
}

// health is the fake mfluxible's /health.
func (m *switchMac) health(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r.URL.Path != "/health" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if !m.up {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "version": "0.9.3", "model_loaded": true,
		"available": []string{"flux2-klein-4b", "flux2-klein-9b", "krea-dev"},
		"model":     map[string]any{"name": m.model, "label": strings.ToUpper(m.model), "quantize": 4},
		"memory":    map[string]any{"active_bytes": 4000000000, "cache_bytes": 300000000, "peak_bytes": 9100000000}})
}

// switchSetup is a local mfluxible (engine 3) running flux2-klein-4b with
// the installer's config.toml under a temporary home, flux2-klein-4b and
// flux2-klein-9b saved, krea-dev not.
func switchSetup(t *testing.T) (*Server, *mux.Router, *switchMac) {
	t.Helper()
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	home := t.TempDir()
	cfg := filepath.Join(home, ".config", "mfluxible", "config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte(switchConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"flux2-klein-4b-q4", "flux2-klein-9b-q4"} {
		tr := filepath.Join(home, ".cache", "mfluxible", name, "transformer")
		if err := os.MkdirAll(tr, 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(tr, "model.safetensors.index.json"), []byte("{}"), 0o644)
		_ = os.WriteFile(filepath.Join(tr, "0.safetensors"), make([]byte, 2048), 0o644)
	}
	mac := &switchMac{cfg: cfg, model: "flux2-klein-4b", up: true, runs: 1, broken: map[string]bool{}, slow: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(mac.health))
	t.Cleanup(srv.Close)
	ec := engine.Config{ID: 3, Name: "mfluxible", Type: engine.TypeMfluxible, BaseURL: srv.URL + "/v1"}
	useEngines(t, []engine.Config{ec}, map[int]engine.Engine{3: engine.NewAdapter(ec, 2)})
	ws, r := oneServer(t)
	ws.runner, ws.home, ws.svcTick, ws.switchWait = mac, home, 10*time.Millisecond, 2*time.Second
	return ws, r, mac
}

func switchTo(t *testing.T, r *mux.Router, key string) (int, actionResult) {
	t.Helper()
	rec := serve(r, adminPost(t, "/admin/engines/3/image-model", url.Values{"model": {key}}))
	var res actionResult
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	return rec.Code, res
}

// waitJob waits for engine 3's job to end.
func waitJob(t *testing.T, ws *Server) serviceJob {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if j, ok := jobOf(ws, 3); ok && j.State != "running" {
			return j
		}
		if time.Now().After(deadline) {
			j, _ := jobOf(ws, 3)
			t.Fatalf("job = %+v after 5 s", j)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestImageModelsTab(t *testing.T) {
	_, r, mac := switchSetup(t)
	page := serve(r, adminGet(t, "/admin/engines/models?engine=3")).Body.String()
	tab := between(page, `id="image-models"`, `</section>`)
	for _, want := range []string{"flux2-klein-4b", "Running now", "flux2-klein-9b", `data-switch="flux2-klein-9b"`, "2 KB",
		"krea-dev", "Not on this Mac", "Downloading image models is Org42's job.",
		"Images are unavailable for a few minutes while mfluxible restarts with flux2-klein-9b."} {
		if !strings.Contains(tab, want) {
			t.Errorf("tab lacks %q", want)
		}
	}
	if strings.Contains(tab, `data-switch="flux2-klein-4b"`) || strings.Contains(tab, `data-switch="krea-dev"`) {
		t.Error("the running model or one not on disk can be switched to")
	}

	mac.env = `{"MFLUXIBLE_MODEL":"flux2-klein-4b"}`
	tab = between(serve(r, adminGet(t, "/admin/engines/models?engine=3")).Body.String(), `id="image-models"`, `</section>`)
	if !strings.Contains(tab, "The launchd agent sets MFLUXIBLE_MODEL") || strings.Contains(tab, "data-switch=") ||
		strings.Contains(tab, "krea-dev") || !strings.Contains(tab, "flux2-klein-4b") {
		t.Errorf("blocked tab:\n%s", tab)
	}
}

func TestSwitchConfirmation(t *testing.T) {
	const gb = 1_000_000_000
	head := []string{"Images are unavailable for a few minutes while mfluxible restarts with flux2-klein-9b.",
		`Its name in the model list changes from flux2-klein-4b to flux2-klein-9b. Apps that ask for the old name get "model not found" until they use the new one.`}
	for name, c := range map[string]struct {
		free   int64
		known  bool
		fit    string
		anyway bool
	}{
		"fits": {30 * gb, true, "It needs about 8.6 GB; about 30 GB is free once FLUX.2-klein-4B leaves memory.", false},
		"does not fit": {5 * gb, true, "It needs about 8.6 GB, but only about 5 GB is free once FLUX.2-klein-4B leaves memory. " +
			"Other models or macOS may have to give up memory, and images may fail.", true},
		"unknown": {0, false, "Whether it fits is not known.", false},
	} {
		lines, anyway := switchConfirm("flux2-klein-4b", "FLUX.2-klein-4B", "flux2-klein-9b", 8_600_000_000, c.free, c.known)
		if want := append(append([]string{}, head...), c.fit); strings.Join(lines, "|") != strings.Join(want, "|") || anyway != c.anyway {
			t.Errorf("%s:\n got %q (anyway %v)\nwant %q (anyway %v)", name, lines, anyway, want, c.anyway)
		}
	}
}

func TestSwitchRefusesAModelNotOnDisk(t *testing.T) {
	_, r, mac := switchSetup(t)
	code, res := switchTo(t, r, "krea-dev")
	if code != http.StatusConflict || res.Message != "krea-dev is not on this Mac. Downloading image models is Org42's job." {
		t.Errorf("%d %q", code, res.Message)
	}
	if b, _ := os.ReadFile(mac.cfg); string(b) != switchConfig {
		t.Errorf("config.toml changed: %q", b)
	}
	if c := mac.commands(); len(c) != 0 {
		t.Errorf("ran %q", c)
	}
}

func TestSwitchRefusesWhenBlocked(t *testing.T) {
	_, r, mac := switchSetup(t)
	mac.env = `{"MFLUXIBLE_MODEL":"flux2-klein-4b"}`
	code, res := switchTo(t, r, "flux2-klein-9b")
	if code != http.StatusConflict || !strings.HasPrefix(res.Message, "The launchd agent sets MFLUXIBLE_MODEL") {
		t.Errorf("%d %q", code, res.Message)
	}
	if b, _ := os.ReadFile(mac.cfg); string(b) != switchConfig {
		t.Errorf("config.toml changed: %q", b)
	}
	if c := mac.commands(); len(c) != 0 {
		t.Errorf("ran %q", c)
	}
}

func TestSwitchModelBacksUpFirst(t *testing.T) {
	_, r, mac := switchSetup(t)
	dir := filepath.Dir(mac.cfg)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	code, res := switchTo(t, r, "flux2-klein-9b")
	if code != http.StatusInternalServerError || res.Message != "gateway42 could not back up config.toml, so nothing was changed." {
		t.Errorf("%d %q", code, res.Message)
	}
	if b, _ := os.ReadFile(mac.cfg); string(b) != switchConfig {
		t.Errorf("config.toml changed: %q", b)
	}
	if c := mac.commands(); len(c) != 0 {
		t.Errorf("ran %q", c)
	}
}

func TestSwitchThatStarts(t *testing.T) {
	ws, r, mac := switchSetup(t)
	code, res := switchTo(t, r, "flux2-klein-9b")
	if code != http.StatusOK || !res.OK || res.Message != "mfluxible is restarting with flux2-klein-9b. This page says when it is ready." {
		t.Fatalf("%d %q", code, res.Message)
	}
	j := waitJob(t, ws)
	if j.State != "done" || j.Message != "mfluxible runs flux2-klein-9b now." || j.Model != "flux2-klein-9b" || j.Previous != "flux2-klein-4b" {
		t.Errorf("job = %+v", j)
	}
	if b, _ := os.ReadFile(mac.cfg); !strings.HasPrefix(string(b), `model = "flux2-klein-9b"`) {
		t.Errorf("config.toml = %q", b)
	}
	if m, _ := filepath.Glob(mac.cfg + ".bak-*"); len(m) != 1 {
		t.Errorf("backups %v, want one", m)
	} else if b, _ := os.ReadFile(m[0]); string(b) != switchConfig {
		t.Errorf("backup = %q", b)
	}
	if n := mac.kickstarts(); n != 1 {
		t.Errorf("%d restarts, want 1: %q", n, mac.commands())
	}
}

func TestSwitchThatDoesNotStartPutsTheOldModelBack(t *testing.T) {
	ws, r, mac := switchSetup(t)
	mac.broken["flux2-klein-9b"] = true
	if code, res := switchTo(t, r, "flux2-klein-9b"); code != http.StatusOK {
		t.Fatalf("%d %q", code, res.Message)
	}
	j := waitJob(t, ws)
	if j.State != "failed" || j.Message != "flux2-klein-9b did not start, so gateway42 put flux2-klein-4b back and restarted mfluxible." {
		t.Errorf("job = %+v", j)
	}
	if b, _ := os.ReadFile(mac.cfg); string(b) != switchConfig {
		t.Errorf("config.toml = %q, want the old one", b)
	}
	if n := mac.kickstarts(); n != 2 {
		t.Errorf("%d restarts, want 2: %q", n, mac.commands())
	}
}

// Putting the old model back is part of the switch: the job runs, and the
// header says so, until the old model answers again.
func TestSwitchWaitsForTheOldModelToComeBack(t *testing.T) {
	ws, r, mac := switchSetup(t)
	mac.broken["flux2-klein-9b"], mac.slow["flux2-klein-4b"] = true, true
	if code, res := switchTo(t, r, "flux2-klein-9b"); code != http.StatusOK {
		t.Fatalf("%d %q", code, res.Message)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if j, _ := jobOf(ws, 3); j.Back {
			if j.State != "running" {
				t.Fatalf("job = %+v while the old model loads", j)
			}
			break
		}
		if time.Now().After(deadline) {
			j, _ := jobOf(ws, 3)
			t.Fatalf("job = %+v, never putting the old model back", j)
		}
		time.Sleep(20 * time.Millisecond)
	}
	ws.omlx.Invalidate(3) // the 2 s cache still holds the reading from before the switch
	head := serve(r, adminGet(t, "/admin/engines/3/header")).Body.String()
	if !strings.Contains(head, "Putting flux2-klein-4b back…") || !strings.Contains(head, "Switching</span>") {
		t.Errorf("header while putting it back:\n%s", head)
	}
	mac.mu.Lock()
	mac.up, mac.model = true, "flux2-klein-4b"
	mac.mu.Unlock()
	if j := waitJob(t, ws); j.State != "failed" || j.Message != "flux2-klein-9b did not start, so gateway42 put flux2-klein-4b back and restarted mfluxible." {
		t.Errorf("job = %+v", j)
	}
}

// When the old model does not come back either, the message says so.
func TestSwitchPutBackThatDoesNotStartEither(t *testing.T) {
	ws, r, mac := switchSetup(t)
	mac.broken["flux2-klein-9b"], mac.broken["flux2-klein-4b"] = true, true
	if code, res := switchTo(t, r, "flux2-klein-9b"); code != http.StatusOK {
		t.Fatalf("%d %q", code, res.Message)
	}
	want := "flux2-klein-9b did not start. gateway42 put flux2-klein-4b back, but mfluxible did not start with it either. Its log on the Host & logs tab says why."
	if j := waitJob(t, ws); j.State != "failed" || j.Message != want {
		t.Errorf("job = %+v\nwant message %q", j, want)
	}
}

func TestSwitchWaitsForTheJob(t *testing.T) {
	ws, r, mac := switchSetup(t)
	ws.svc.mu.Lock()
	ws.svc.jobs[3] = &serviceJob{Verb: "switch", Model: "flux2-klein-9b", Previous: "flux2-klein-4b", Since: time.Now(), State: "running"}
	ws.svc.mu.Unlock()
	if code, res := switchTo(t, r, "flux2-klein-9b"); code != http.StatusConflict || res.Message != "mfluxible is still switching to flux2-klein-9b" {
		t.Errorf("%d %q", code, res.Message)
	}
	rec := serve(r, adminPost(t, "/admin/engines/3/service/stop", nil))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "mfluxible is still switching to flux2-klein-9b") {
		t.Errorf("stop: %d %s", rec.Code, rec.Body)
	}
	head := serve(r, adminGet(t, "/admin/engines/3/header")).Body.String()
	if !strings.Contains(head, "Switching to flux2-klein-9b… since ") {
		t.Errorf("header:\n%s", head)
	}
	if c := mac.commands(); len(c) != 0 {
		t.Errorf("ran %q", c)
	}
}
