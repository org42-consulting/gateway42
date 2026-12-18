package web

import (
	"context"
	"errors"
	"fmt"
	"gateway42/internal/engine"
	"gateway42/internal/monitor"
	"gateway42/internal/store"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/mux"
)

// svcRunner stands in for a Mac with Homebrew and no com.omlx.serve agent,
// whatever machine the tests run on: brew reports sh.brew.omlx running, and every service verb is recorded (optionally
// blocking until released, or flipping the fake oMLX up or down).
type svcRunner struct {
	mu      sync.Mutex
	ran     []string
	release chan struct{}
	after   func(cmd string)
	logPath string // brew's log_path; default /opt/homebrew/var/log/omlx.log
	mute    bool   // brew services gives no answer
}

func (f *svcRunner) LookPath(name string) (string, error) {
	if name == "/opt/homebrew/bin/brew" {
		return name, nil
	}
	return "", errors.New("not here")
}

func (f *svcRunner) Exists(string) bool { return false }

func (f *svcRunner) Output(_ context.Context, name string, args ...string) ([]byte, error) {
	switch k := strings.Join(append([]string{name}, args...), " "); {
	case strings.HasSuffix(k, "list --versions omlx"):
		return []byte("omlx 0.8.4\n"), nil
	case strings.HasSuffix(k, "services info omlx --json"):
		if f.mute {
			return nil, context.DeadlineExceeded
		}
		lp := f.logPath
		if lp == "" {
			lp = "/opt/homebrew/var/log/omlx.log"
		}
		return []byte(`[{"service_name":"sh.brew.omlx","running":true,"loaded":true,"pid":4242,
			"file":"/Users/u/Library/LaunchAgents/sh.brew.omlx.plist","command":"omlx serve","log_path":"` + lp + `"}]`), nil
	case strings.HasPrefix(k, "lsof"):
		return []byte("p4242\ncPython\n"), nil
	}
	return nil, exec.ErrNotFound
}

func (f *svcRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	cmd := strings.Join(append([]string{name}, args...), " ")
	f.mu.Lock()
	f.ran = append(f.ran, cmd)
	rel, after := f.release, f.after
	f.mu.Unlock()
	if rel != nil {
		<-rel
	}
	if after != nil {
		after(cmd)
	}
	return nil, nil
}

func (f *svcRunner) commands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.ran {
		if strings.Contains(c, "services") || strings.HasPrefix(c, "launchctl") {
			out = append(out, c)
		}
	}
	return out
}

// svcOMLX is an oMLX whose /health answers while up is true.
func svcOMLX(t *testing.T, up *atomic.Bool) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" && !up.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(`{"status":"healthy"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// serviceSetup serves an oMLX engine at baseURL (the fake's, which is local)
// with fake host tools, short waits and logPath as the server log.
func serviceSetup(t *testing.T, baseURL string, f *svcRunner, logPath string) (*Server, *mux.Router) {
	t.Helper()
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	ec := engine.Config{ID: 1, Name: "studio", Type: engine.TypeOMLX, BaseURL: baseURL, APIKey: liveKey}
	useEngines(t, []engine.Config{ec}, map[int]engine.Engine{1: engine.NewAdapter(ec, 2)})
	ws, r := oneServer(t)
	ws.runner, ws.svcWait, ws.svcTick, ws.omlxLogPath = f, 2*time.Second, 20*time.Millisecond, logPath
	return ws, r
}

func TestServiceTabOnlyLocal(t *testing.T) {
	var up atomic.Bool
	up.Store(true)
	srv := svcOMLX(t, &up)
	_, r := serviceSetup(t, srv.URL, &svcRunner{}, "")
	page := serve(r, adminGet(t, "/admin/engines/service?engine=1")).Body.String()
	if !strings.Contains(page, `aria-current="page">Host &amp; logs`) || !strings.Contains(page, "Loading the supervisor") {
		t.Error("local engine: Host & logs tab missing")
	}

	_, r = serviceSetup(t, "http://192.168.1.20:8000", &svcRunner{}, "")
	page = serve(r, adminGet(t, "/admin/engines?engine=1")).Body.String()
	if strings.Contains(page, `href="/admin/engines/service`) {
		t.Error("remote engine offers the Service tab")
	}
	for _, p := range []string{"/admin/engines/1/service", "/admin/engines/1/service/log"} {
		if rec := serve(r, adminGet(t, p)); rec.Code != 404 {
			t.Errorf("remote %s: %d, want 404", p, rec.Code)
		}
	}
	if rec := serve(r, adminPost(t, "/admin/engines/1/service/restart", nil)); rec.Code != 404 {
		t.Errorf("remote restart: %d, want 404", rec.Code)
	}
}

func TestServiceStatusShowsSupervisor(t *testing.T) {
	var up atomic.Bool
	up.Store(true)
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, "")
	body := serve(r, adminGet(t, "/admin/engines/1/service")).Body.String()
	for _, want := range []string{"Homebrew service", "sh.brew.omlx", "4242", "/opt/homebrew/var/log/omlx.log", "omlx 0.8.4"} {
		if !strings.Contains(body, want) {
			t.Errorf("status lacks %q", want)
		}
	}
}

// When brew does not answer, the page neither claims that nothing runs oMLX
// nor acts on what is left.
func TestServiceUnreadProbe(t *testing.T) {
	var up atomic.Bool
	up.Store(true)
	f := &svcRunner{mute: true}
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, f, "")
	body := serve(r, adminGet(t, "/admin/engines/1/service")).Body.String()
	if !strings.Contains(body, "brew or launchctl did not answer") || strings.Contains(body, "when Homebrew installed it") {
		t.Errorf("status = %s", body)
	}
	rec := serve(r, adminPost(t, "/admin/engines/1/service/restart", nil))
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), "brew or launchctl did not answer") {
		t.Errorf("restart: %d %s", rec.Code, rec.Body)
	}
	if c := f.commands(); len(c) != 0 {
		t.Errorf("ran %q", c)
	}
}

func TestServiceActionRunsCommand(t *testing.T) {
	var up atomic.Bool
	up.Store(true)
	f := &svcRunner{}
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, f, "")
	rec := serve(r, adminPost(t, "/admin/engines/1/service/restart", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "answering") {
		t.Errorf("restart: %d %s", rec.Code, rec.Body)
	}
	if c := f.commands(); len(c) != 1 || !strings.HasSuffix(c[0], "brew services restart omlx") {
		t.Errorf("ran %q", c)
	}
}

func TestServiceStopWaitsForDown(t *testing.T) {
	var up atomic.Bool
	up.Store(true)
	f := &svcRunner{after: func(string) { go func() { time.Sleep(100 * time.Millisecond); up.Store(false) }() }}
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, f, "")
	rec := serve(r, adminPost(t, "/admin/engines/1/service/stop", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "stopped") || !strings.Contains(rec.Body.String(), "until") {
		t.Errorf("stop: %d %s", rec.Code, rec.Body)
	}
}

func TestServiceStopRecordsAdminStop(t *testing.T) {
	var up atomic.Bool
	up.Store(true)
	f := &svcRunner{after: func(cmd string) {
		starting := strings.HasSuffix(cmd, " start omlx")
		go func() { time.Sleep(50 * time.Millisecond); up.Store(starting) }()
	}}
	ws, r := serviceSetup(t, svcOMLX(t, &up).URL, f, "")
	ws.monitor = monitor.New(monitor.Options{Store: st, Interval: 15 * time.Second})
	if rec := serve(r, adminPost(t, "/admin/engines/1/service/stop", nil)); rec.Code != 200 {
		t.Fatalf("stop: %d %s", rec.Code, rec.Body)
	}
	if raw, _, _ := st.Setting("monitor_admin_stops"); !strings.Contains(raw, `"1":`) {
		t.Errorf("after a stop, admin stops = %q; want engine 1 listed", raw)
	}
	if rec := serve(r, adminPost(t, "/admin/engines/1/service/start", nil)); rec.Code != 200 {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	if raw, _, _ := st.Setting("monitor_admin_stops"); strings.Contains(raw, `"1":`) {
		t.Errorf("after a start, admin stops = %q; want engine 1 gone", raw)
	}
}

// The dashboard refreshes right after a Start: the monitor must already have
// seen the engine answer, or the page says "not answering" again.
func TestServiceActionRefreshesTheMonitor(t *testing.T) {
	var up atomic.Bool // down until started
	f := &svcRunner{after: func(cmd string) { up.Store(strings.HasSuffix(cmd, " start omlx")) }}
	srv := svcOMLX(t, &up)
	ws, r := serviceSetup(t, srv.URL, f, "")
	ws.monitor = monitor.New(monitor.Options{Store: st, Interval: 15 * time.Second, Sources: monitor.Sources{
		Engines: func() []engine.Config {
			return []engine.Config{{ID: 1, Name: "studio", Type: engine.TypeOMLX, BaseURL: srv.URL}}
		},
		ReadEngine: func(context.Context, engine.Config) monitor.EngineReading {
			if up.Load() {
				return monitor.EngineReading{State: "running"}
			}
			return monitor.EngineReading{State: "down"}
		},
	}})
	ws.monitor.Tick(context.Background())
	if got := ws.monitor.Latest().Engines[0].Reading.State; got != "down" {
		t.Fatalf("before the start the monitor says %q, want down", got)
	}
	if rec := serve(r, adminPost(t, "/admin/engines/1/service/start", nil)); rec.Code != 200 {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	if got := ws.monitor.Latest().Engines[0].Reading.State; got != "running" {
		t.Errorf("after a start the monitor still says %q, want running", got)
	}
}

// stoppedStudio is a local oMLX the admin stopped an hour ago, watched by a
// monitor that reads it as it is. during runs inside the wait for it to answer.
func stoppedStudio(t *testing.T, during func(m *monitor.Monitor, up *atomic.Bool)) (*Server, *mux.Router, *atomic.Bool) {
	up := &atomic.Bool{}
	f := &svcRunner{}
	srv := svcOMLX(t, up)
	ws, r := serviceSetup(t, srv.URL, f, "")
	start := time.Now().Add(-time.Hour)
	var reads atomic.Int64 // each look at the clock is one check later
	ws.monitor = monitor.New(monitor.Options{Store: st, Interval: 15 * time.Second,
		Now: func() time.Time { return start.Add(time.Duration(reads.Add(1)) * 15 * time.Second) },
		Sources: monitor.Sources{
			Engines: func() []engine.Config {
				return []engine.Config{{ID: 1, Name: "studio", Type: engine.TypeOMLX, BaseURL: srv.URL}}
			},
			ReadEngine: func(context.Context, engine.Config) monitor.EngineReading {
				if up.Load() {
					return monitor.EngineReading{State: "running"}
				}
				return monitor.EngineReading{State: "down"}
			},
		}})
	f.after = func(string) {
		if during != nil {
			go during(ws.monitor, up)
		}
	}
	return ws, r, up
}

func outages(t *testing.T) []store.AlertEvent {
	t.Helper()
	evs, err := st.AlertEvents(store.AlertQuery{})
	if err != nil {
		t.Fatal(err)
	}
	var out []store.AlertEvent
	for _, e := range evs {
		if e.Key == "engine-down" {
			out = append(out, e)
		}
	}
	return out
}

// oMLX takes a while to load its models. Until it answers it is still stopped
// by the admin, or being restarted by the admin, and not an outage.
func TestServiceStartAndRestartAreNotOutages(t *testing.T) {
	for _, verb := range []string{"start", "restart"} {
		t.Run(verb, func(t *testing.T) {
			ws, r, up := stoppedStudio(t, func(m *monitor.Monitor, up *atomic.Bool) {
				up.Store(false)
				time.Sleep(60 * time.Millisecond) // the handler is waiting by now
				for i := 0; i < 3; i++ {
					m.Tick(context.Background())
				}
				up.Store(true)
			})
			if verb == "start" {
				ws.monitor.RecordAdminStop(1)
			} else {
				up.Store(true)
			}
			for i := 0; i < 3; i++ {
				ws.monitor.Tick(context.Background())
			}
			if rec := serve(r, adminPost(t, "/admin/engines/1/service/"+verb, nil)); rec.Code != 200 {
				t.Fatalf("%s: %d %s", verb, rec.Code, rec.Body)
			}
			if got := outages(t); len(got) != 0 {
				t.Errorf("the %s is in the history as an outage: %+v", verb, got)
			}
			if raw, _, _ := st.Setting("monitor_admin_stops"); strings.Contains(raw, `"1":`) {
				t.Errorf("after the %s, admin stops = %q; want engine 1 gone", verb, raw)
			}
		})
	}
}

func TestServiceStartThatFailsIsAnOutage(t *testing.T) {
	ws, r, _ := stoppedStudio(t, nil)
	ws.svcWait = 100 * time.Millisecond
	ws.monitor.RecordAdminStop(1)
	ws.monitor.Tick(context.Background())
	if rec := serve(r, adminPost(t, "/admin/engines/1/service/start", nil)); rec.Code != 504 {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	for i := 0; i < 2; i++ {
		ws.monitor.Tick(context.Background())
	}
	if got := outages(t); len(got) != 1 {
		t.Errorf("outages = %+v, want one: it was started and does not answer", got)
	}
}

func TestServiceStartTimesOut(t *testing.T) {
	var up atomic.Bool // stays down
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, "")
	rec := serve(r, adminPost(t, "/admin/engines/1/service/start", nil))
	if rec.Code != 504 || !strings.Contains(rec.Body.String(), "log") {
		t.Errorf("start that never answers: %d %s", rec.Code, rec.Body)
	}
}

func TestServiceActionOneAtATime(t *testing.T) {
	var up atomic.Bool
	up.Store(true)
	f := &svcRunner{release: make(chan struct{})}
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, f, "")
	first := make(chan int)
	go func() { first <- serve(r, adminPost(t, "/admin/engines/1/service/restart", nil)).Code }()
	for i := 0; i < 200 && len(f.commands()) == 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if rec := serve(r, adminPost(t, "/admin/engines/1/service/restart", nil)); rec.Code != 409 {
		t.Errorf("second action while one runs: %d, want 409", rec.Code)
	}
	close(f.release)
	if c := <-first; c != 200 {
		t.Errorf("first action: %d", c)
	}
	if c := f.commands(); len(c) != 1 {
		t.Errorf("ran %q, want one command", c)
	}
}

// TestServiceLockIsHostWide: two engine rows for the same local oMLX drive one
// launchd service, so an action on either blocks the other.
func TestServiceLockIsHostWide(t *testing.T) {
	var up atomic.Bool
	up.Store(true)
	srv := svcOMLX(t, &up)
	f := &svcRunner{release: make(chan struct{})}
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	ecs := []engine.Config{
		{ID: 1, Name: "a", Type: engine.TypeOMLX, BaseURL: srv.URL, APIKey: liveKey},
		{ID: 2, Name: "b", Type: engine.TypeOMLX, BaseURL: strings.Replace(srv.URL, "127.0.0.1", "localhost", 1), APIKey: liveKey},
	}
	useEngines(t, ecs, map[int]engine.Engine{1: engine.NewAdapter(ecs[0], 2), 2: engine.NewAdapter(ecs[1], 2)})
	ws, r := oneServer(t)
	ws.runner, ws.svcWait, ws.svcTick = f, 2*time.Second, 20*time.Millisecond
	first := make(chan int)
	go func() { first <- serve(r, adminPost(t, "/admin/engines/1/service/restart", nil)).Code }()
	for i := 0; i < 200 && len(f.commands()) == 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	second := make(chan int, 1)
	go func() { second <- serve(r, adminPost(t, "/admin/engines/2/service/stop", nil)).Code }()
	select {
	case c := <-second:
		if c != 409 {
			t.Errorf("stop on engine 2 while engine 1 restarts: %d, want 409", c)
		}
	case <-time.After(time.Second):
		t.Error("stop on engine 2 ran launchd while engine 1's restart was running")
	}
	close(f.release)
	<-first
}

func TestServiceUnknownVerb(t *testing.T) {
	var up atomic.Bool
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, "")
	if rec := serve(r, adminPost(t, "/admin/engines/1/service/uninstall", nil)); rec.Code != 400 {
		t.Errorf("unknown verb: %d, want 400", rec.Code)
	}
}

func TestServiceLogFiltersAndMasks(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "server.log")
	os.WriteFile(logPath, []byte(`2026-12-03 18:00:00,001 - omlx.server - INFO - started
2026-12-03 18:00:01,002 - omlx.server - WARNING - client sent Authorization: Bearer abcdef1234567890
2026-12-03 18:00:02,003 - omlx.engine - ERROR - load failed
Traceback (most recent call last):
RuntimeError: out of memory
`), 0o600)
	var up atomic.Bool
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, logPath)
	body := serve(r, adminGet(t, "/admin/engines/1/service/log?level=warning")).Body.String()
	if strings.Contains(body, "started") || !strings.Contains(body, "load failed") || !strings.Contains(body, "out of memory") {
		t.Errorf("level filter: %s", body)
	}
	if strings.Contains(body, "abcdef1234567890") || !strings.Contains(body, "Bearer ••••") {
		t.Errorf("token not masked: %s", body)
	}
	body = serve(r, adminGet(t, "/admin/engines/1/service/log?q=memory")).Body.String()
	if !strings.Contains(body, "load failed") || strings.Contains(body, "Bearer") {
		t.Errorf("text filter: %s", body)
	}
}

func TestServiceLogMissing(t *testing.T) {
	var up atomic.Bool
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, filepath.Join(t.TempDir(), "nope.log"))
	rec := serve(r, adminGet(t, "/admin/engines/1/service/log"))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "nope.log") {
		t.Errorf("missing log: %d %s", rec.Code, rec.Body)
	}
}

func TestServiceNeedsCSRF(t *testing.T) {
	var up atomic.Bool
	srv := svcOMLX(t, &up)
	withTestDB(t)
	withSessionStore(t)
	ec := engine.Config{ID: 1, Name: "studio", Type: engine.TypeOMLX, BaseURL: srv.URL, APIKey: liveKey}
	useEngines(t, []engine.Config{ec}, map[int]engine.Engine{1: engine.NewAdapter(ec, 2)})
	router := setupRouter()
	req := requestWithSession(t, http.MethodPost, "/admin/engines/1/service/stop", map[interface{}]interface{}{"admin": true, csrfSessionKey: testCSRF})
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Body = io.NopCloser(strings.NewReader(""))
	if rec := serve(router, req); rec.Code != http.StatusForbidden {
		t.Errorf("stop without token: %d, want 403", rec.Code)
	}
}

func TestPortOf(t *testing.T) {
	for in, want := range map[string]int{
		"http://127.0.0.1:8000": 8000, "http://localhost": 80, "https://localhost/v1": 443, "localhost:9000": 9000, "": 8000,
	} {
		if got := portOf(in); got != want {
			t.Errorf("portOf(%q) = %d, want %d", in, got, want)
		}
	}
}

// TestWaitHealthExpiredContext: with the action's time used up, /health
// cannot be asked; that is not proof oMLX stopped.
func TestWaitHealthExpiredContext(t *testing.T) {
	var up atomic.Bool
	up.Store(true) // still answering
	srv := svcOMLX(t, &up)
	a := engine.NewAdapter(engine.Config{ID: 1, Type: engine.TypeOMLX, BaseURL: srv.URL, APIKey: liveKey}, 2)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitHealth(ctx, a, false, time.Second, 10*time.Millisecond); err == nil {
		t.Error("stop reported done although the time ran out and oMLX still answers")
	}
	if err := waitHealth(context.Background(), a, true, time.Second, 10*time.Millisecond); err != nil {
		t.Errorf("up and wanted up: %v", err)
	}
}

// TestServiceLogMasksBeforeFilter: the text filter sees what the page shows,
// so typing the start of a logged key cannot confirm it.
func TestServiceLogMasksBeforeFilter(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "server.log")
	os.WriteFile(logPath, []byte("2026-12-03 18:00:00,001 - omlx.server - INFO - client key omlx-0123456789abcdef0123456789abcdef\n"), 0o600)
	var up atomic.Bool
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, logPath)
	body := serve(r, adminGet(t, "/admin/engines/1/service/log?q=omlx-0123")).Body.String()
	if strings.Contains(body, "client key") {
		t.Errorf("the filter matched the masked key: %s", body)
	}
	body = serve(r, adminGet(t, "/admin/engines/1/service/log?q=client")).Body.String()
	if !strings.Contains(body, "client key omlx-••••") {
		t.Errorf("masked line: %s", body)
	}
}

func TestServiceLogEmpty(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "server.log")
	os.WriteFile(logPath, nil, 0o600)
	var up atomic.Bool
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, logPath)
	body := serve(r, adminGet(t, "/admin/engines/1/service/log")).Body.String()
	if !strings.Contains(body, "The log is empty") || strings.Contains(body, "No entries match") {
		t.Errorf("empty log: %s", body)
	}
}

// TestServiceLogFirstLoadFindsSupervisorLog: with no ~/.omlx/logs/server.log,
// the log section finds the supervisor's log itself instead of waiting for a
// status probe to have run.
func TestServiceLogFirstLoadFindsSupervisorLog(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	sup := filepath.Join(t.TempDir(), "omlx.log")
	os.WriteFile(sup, []byte("2026-12-03 18:00:00,001 - omlx.server - INFO - from the supervisor log\n"), 0o600)
	var up atomic.Bool
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{logPath: sup}, "")
	body := serve(r, adminGet(t, "/admin/engines/1/service/log")).Body.String()
	if !strings.Contains(body, "from the supervisor log") {
		t.Errorf("first log load: %s", body)
	}
}

// TestServiceStatusShowsModelsVolume: the models may live on another disk than
// the one the System page reads, so the supervisor card names their folder
// (model.model_dirs) and how full its volume is.
func TestServiceStatusShowsModelsVolume(t *testing.T) {
	models := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/admin/api/global-settings" {
			w.Write([]byte(`{"model":{"model_dirs":["` + models + `"],"model_dir":"/nowhere"}}`))
			return
		}
		w.Write([]byte(`{"status":"healthy"}`))
	}))
	t.Cleanup(srv.Close)
	_, r := serviceSetup(t, srv.URL, &svcRunner{}, "")
	body := serve(r, adminGet(t, "/admin/engines/1/service")).Body.String()
	if !strings.Contains(body, models) || !regexp.MustCompile(`\d+% of [0-9.]+ [GT]B used`).MatchString(body) {
		t.Errorf("the supervisor card does not name the models folder %s and how full its volume is: %s", models, body)
	}
}

// An oMLX that does not say where its models are gets no models line: the home
// folder is a guess, not its answer.
func TestServiceStatusLeavesOutUnknownModelsFolder(t *testing.T) {
	var up atomic.Bool
	up.Store(true)
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, "")
	if body := serve(r, adminGet(t, "/admin/engines/1/service")).Body.String(); strings.Contains(body, "Copy the models folder") {
		t.Errorf("names a models folder nobody reported: %s", body)
	}
}

// TestServiceLogDownload: the whole current log (not only the 200 lines the
// page shows), keys masked, as a file.
func TestServiceLogDownload(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "server.log")
	var sb strings.Builder
	for i := 0; i < 500; i++ {
		fmt.Fprintf(&sb, "2026-12-03 18:00:00,%03d - omlx.server - INFO - line %d\n", i%1000, i)
	}
	sb.WriteString("2026-12-03 18:00:01,000 - omlx.server - WARNING - client sent Authorization: Bearer abcdef1234567890 key omlx-0123456789abcdef0123456789abcdef\n")
	os.WriteFile(logPath, []byte(sb.String()), 0o600)
	var up atomic.Bool
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, logPath)
	rec := serve(r, adminGet(t, "/admin/engines/1/service/log/download"))
	body := rec.Body.String()
	if rec.Code != 200 {
		t.Fatalf("download: %d %s", rec.Code, body)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") || !strings.Contains(cd, ".log") {
		t.Errorf("Content-Disposition = %q", cd)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("Content-Type = %q", ct)
	}
	if !strings.Contains(body, "- line 0\n") || !strings.Contains(body, "- line 499\n") {
		t.Error("download is not the whole log")
	}
	if strings.Contains(body, "abcdef1234567890") || strings.Contains(body, "0123456789abcdef0123") ||
		!strings.Contains(body, "Bearer ••••") || !strings.Contains(body, "omlx-••••") {
		t.Errorf("keys not masked: %s", body[len(body)-200:])
	}
}

func TestServiceLogDownloadMissingAndRemote(t *testing.T) {
	var up atomic.Bool
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, filepath.Join(t.TempDir(), "nope.log"))
	if rec := serve(r, adminGet(t, "/admin/engines/1/service/log/download")); rec.Code != 404 {
		t.Errorf("missing log: %d", rec.Code)
	}
	_, r = serviceSetup(t, "http://192.168.1.20:8000", &svcRunner{}, "")
	if rec := serve(r, adminGet(t, "/admin/engines/1/service/log/download")); rec.Code != 404 {
		t.Errorf("remote engine: %d", rec.Code)
	}
}

func TestServiceTabOffersLogDownload(t *testing.T) {
	var up atomic.Bool
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, "")
	page := serve(r, adminGet(t, "/admin/engines/service?engine=1")).Body.String()
	if !strings.Contains(page, `href="/admin/engines/1/service/log/download"`) {
		t.Error("the Service tab has no log download link")
	}
}

func TestEngineLogShortTail(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "server.log")
	var b strings.Builder
	for i := 0; i < 50; i++ {
		fmt.Fprintf(&b, "2026-12-03 18:00:%02d,000 - omlx.server - INFO - line %d\n", i, i)
	}
	b.WriteString("2026-12-03 18:01:00,000 - omlx.server - DEBUG - a debug line\n")
	os.WriteFile(logPath, []byte(b.String()), 0o600)
	var up atomic.Bool
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, logPath)
	for _, target := range []string{"/admin/engines/1/service/log?short=1", "/admin/engines/1/service/log?short=1&level=debug&group=1&q=line+1"} {
		body := serve(r, adminGet(t, target)).Body.String()
		if n := strings.Count(body, `class="svc-line`); n != 20 {
			t.Errorf("%s: %d lines, want the last 20", target, n)
		}
		if !strings.Contains(body, "line 30</div>") || !strings.Contains(body, "line 49</div>") || strings.Contains(body, "line 29</div>") {
			t.Errorf("%s: not the last 20 entries: %s", target, body)
		}
		if strings.Contains(body, "a debug line") || strings.Contains(body, "hl-levels") {
			t.Errorf("%s: the short tail is info and up, without level buttons", target)
		}
	}
}

func TestEnginePageLinksToTheLogsPage(t *testing.T) {
	var up atomic.Bool
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, "")
	page := serve(r, adminGet(t, "/admin/engines/service?engine=1")).Body.String()
	if strings.Contains(page, "svc-log-q") || strings.Contains(page, "svc-log-group") {
		t.Error("the Host & logs tab still has the filter or Repeated problems")
	}
	for _, want := range []string{
		`Search, levels and repeated problems: <a href="/admin/logs?source=engine-1">Logs page</a>`,
		`id="svc-log-follow" checked`, `href="/admin/engines/1/service/log/download"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the Host & logs tab has no %s", want)
		}
	}
}
