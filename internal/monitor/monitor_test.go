package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"gateway42/internal/alert"
	"gateway42/internal/engine"
	"gateway42/internal/host"
	"gateway42/internal/store"
)

// ── fakes ────────────────────────────────────────────────────────────────────

// fakeStore keeps everything in memory and applies a diff the way the real
// store does: an Updated or Closed that matches no open event fails the tick.
type fakeStore struct {
	mu       sync.Mutex
	settings map[string]string
	events   []store.AlertEvent
	nextID   int64
	saves    int // successful SaveTick calls
	hosts    []store.HostSample
	engines  []store.EngineSample
	last     time.Time
	failSave error
	prunes   []string
}

func newFakeStore() *fakeStore { return &fakeStore{settings: map[string]string{}} }

func (f *fakeStore) SaveTick(h *store.HostSample, es []store.EngineSample, d store.AlertDiff) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failSave != nil {
		return f.failSave
	}
	events := append([]store.AlertEvent(nil), f.events...)
	find := func(id int64) int {
		for i := range events {
			if events[i].ID == id && events[i].ClearedAt.IsZero() {
				return i
			}
		}
		return -1
	}
	nextID := f.nextID
	for _, e := range d.Opened {
		nextID++
		e.ID = nextID
		events = append(events, e)
	}
	for _, e := range d.Updated {
		i := find(e.ID)
		if i < 0 {
			return fmt.Errorf("update %d: no open event", e.ID)
		}
		events[i].Severity, events[i].Peak, events[i].Text = e.Severity, e.Peak, e.Text
	}
	for _, e := range d.Closed {
		i := find(e.ID)
		if i < 0 {
			return fmt.Errorf("close %d: no open event", e.ID)
		}
		events[i].ClearedAt, events[i].Ended = e.ClearedAt, e.Ended
	}
	f.events, f.nextID = events, nextID
	if h != nil {
		f.hosts = append(f.hosts, *h)
		f.last = h.At
	}
	for _, e := range es {
		f.engines = append(f.engines, e)
		f.last = e.At
	}
	f.saves++
	return nil
}

func (f *fakeStore) LastSampleAt() (time.Time, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.last, !f.last.IsZero(), nil
}

func (f *fakeStore) OpenAlertEvents() ([]store.AlertEvent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.AlertEvent
	for _, e := range f.events {
		if e.ClearedAt.IsZero() {
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartedAt.Before(out[j].StartedAt) })
	return out, nil
}

func (f *fakeStore) Setting(key string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.settings[key]
	return v, ok, nil
}

func (f *fakeStore) SetSetting(key, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settings[key] = value
	return nil
}

func (f *fakeStore) PruneMonitor(now time.Time, sampleDays, eventDays int) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prunes = append(f.prunes, fmt.Sprintf("%d/%d", sampleDays, eventDays))
	return 0, nil
}

// seed puts an event in the store as if an earlier run had opened it.
func (f *fakeStore) seed(e store.AlertEvent) store.AlertEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	e.ID = f.nextID
	f.events = append(f.events, e)
	return e
}

func (f *fakeStore) find(key, subject string) []store.AlertEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.AlertEvent
	for _, e := range f.events {
		if e.Key == key && e.Subject == subject {
			out = append(out, e)
		}
	}
	return out
}

// box is a fake set of sources: engines, their readings, the Mac.
type box struct {
	mu         sync.Mutex
	cfgs       []engine.Config
	readings   map[int]EngineReading
	host       host.Reading
	sup        map[int]*host.Service
	supCalls   int
	quotaCalls int
	quotas     []store.QuotaUsage
	hostGate   chan struct{} // non-nil: ReadHost waits on it
	hostIn     chan struct{} // closed when ReadHost is entered
}

var omlxCfg = engine.Config{ID: 1, Name: "oMLX", Type: engine.TypeOMLX, BaseURL: "http://127.0.0.1:8000/v1"}

func newBox() *box {
	return &box{
		cfgs:     []engine.Config{omlxCfg},
		readings: map[int]EngineReading{1: running()},
		host:     host.Reading{CPUPct: 10, GPUPct: 5, MemUsed: 40, MemTotal: 100, DiskUsed: 50, DiskTotal: 100, Thermal: "nominal"},
		sup:      map[int]*host.Service{},
	}
}

func running() EngineReading {
	return EngineReading{State: "running", Active: 0, Waiting: 0, TotalRequests: 10, MemUsed: 1, MemCeiling: 2, Pressure: "ok", Models: 1}
}

func down() EngineReading {
	return EngineReading{State: "down", Active: -1, Waiting: -1, TotalRequests: -1, MemUsed: -1, MemCeiling: -1, Models: -1}
}

func (b *box) set(id int, r EngineReading) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.readings[id] = r
}

func (b *box) sources() Sources {
	return Sources{
		Engines: func() []engine.Config {
			b.mu.Lock()
			defer b.mu.Unlock()
			return append([]engine.Config(nil), b.cfgs...)
		},
		ReadEngine: func(ctx context.Context, c engine.Config) EngineReading {
			b.mu.Lock()
			defer b.mu.Unlock()
			return b.readings[c.ID]
		},
		ReadHost: func(ctx context.Context) host.Reading {
			b.mu.Lock()
			gate, in := b.hostGate, b.hostIn
			b.mu.Unlock()
			if gate != nil {
				close(in)
				<-gate
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			return b.host
		},
		ProbeSupervisor: func(ctx context.Context, c engine.Config) *host.Service {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.supCalls++
			return b.sup[c.ID]
		},
		Quotas: func() ([]store.QuotaUsage, error) {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.quotaCalls++
			return b.quotas, nil
		},
	}
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

var t0 = time.Date(2027, 1, 15, 10, 0, 0, 0, time.Local)

func newMon(fs *fakeStore, b *box, clk *clock, sinks ...Sink) *Monitor {
	return New(Options{Sources: b.sources(), Store: fs, Interval: 15 * time.Second, SampleDays: 7, Now: clk.now, Sinks: sinks})
}

// tickEvery ticks n times, one interval apart, starting at the clock's time.
func tickEvery(m *Monitor, clk *clock, n int) {
	for i := 0; i < n; i++ {
		if i > 0 {
			clk.advance(15 * time.Second)
		}
		m.Tick(context.Background())
	}
}

func openKeys(s Snapshot) string {
	var k []string
	for _, e := range s.Open {
		k = append(k, e.Key+"/"+e.Subject+"/"+e.Severity)
	}
	return strings.Join(k, ",")
}

// ── tests ────────────────────────────────────────────────────────────────────

func TestTickStoresSamplesAndOpensAlert(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	b.set(1, down())
	m := newMon(fs, b, clk)

	m.Tick(context.Background())
	if got := fs.find(alert.KeyEngineDown, "engine:1"); len(got) != 0 {
		t.Fatalf("one failed read opened %+v", got)
	}
	clk.advance(15 * time.Second)
	m.Tick(context.Background())
	got := fs.find(alert.KeyEngineDown, "engine:1")
	if len(got) != 1 || got[0].Severity != "critical" || got[0].Text != "oMLX is not answering" || !got[0].StartedAt.Equal(t0.Add(15*time.Second)) {
		t.Fatalf("engine-down events = %+v, want one critical opened at the second tick", got)
	}
	if fs.saves != 2 || len(fs.hosts) != 2 || len(fs.engines) != 2 {
		t.Errorf("saves %d, host rows %d, engine rows %d; want 2 each", fs.saves, len(fs.hosts), len(fs.engines))
	}
	if fs.engines[1].State != "down" || fs.engines[1].Active != -1 || fs.hosts[1].CPUPct != 10 {
		t.Errorf("samples = %+v / %+v", fs.engines[1], fs.hosts[1])
	}
	snap := m.Latest()
	if !snap.At.Equal(clk.now()) || !snap.HasHost || len(snap.Engines) != 1 || openKeys(snap) != "engine-down/engine:1/critical" {
		t.Errorf("Latest() = At %v HasHost %v engines %d open %q", snap.At, snap.HasHost, len(snap.Engines), openKeys(snap))
	}
	if es := snap.Engines[0]; es.Config.ID != 1 || es.Reading.State != "down" || !es.DownSince.Equal(t0) {
		t.Errorf("engine status = %+v, want down since the first failed read", es)
	}
}

func TestTickClearsWhenEngineAnswersAgain(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	b.set(1, down())
	m := newMon(fs, b, clk)
	tickEvery(m, clk, 2)
	b.set(1, running())
	clk.advance(15 * time.Second)
	m.Tick(context.Background())
	got := fs.find(alert.KeyEngineDown, "engine:1")
	if len(got) != 1 || got[0].Ended != store.EndedCleared || !got[0].ClearedAt.Equal(clk.now()) {
		t.Fatalf("engine-down = %+v, want cleared now", got)
	}
	if s := m.Latest(); len(s.Open) != 0 || !s.Engines[0].DownSince.IsZero() {
		t.Errorf("after recovery: open %q, down since %v", openKeys(s), s.Engines[0].DownSince)
	}
}

func TestTickAfterSleepRecordsGapAndClosesOpenAlerts(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	b.set(1, down())
	m := newMon(fs, b, clk)
	tickEvery(m, clk, 2) // engine-down opens at the second tick
	last := clk.now()
	clk.advance(10 * time.Minute)
	m.Tick(context.Background())

	downs := fs.find(alert.KeyEngineDown, "engine:1")
	if len(downs) != 2 {
		t.Fatalf("engine-down events = %+v, want the old one closed and a new one", downs)
	}
	if downs[0].Ended != store.EndedGatewayStopped || !downs[0].ClearedAt.Equal(last) {
		t.Errorf("old event = %+v, want ended gateway42-stopped at the last tick", downs[0])
	}
	if !downs[1].ClearedAt.IsZero() || !downs[1].StartedAt.Equal(clk.now()) {
		t.Errorf("new event = %+v, want open from now", downs[1])
	}
	gaps := fs.find(alert.KeyGap, alert.SubjectGateway)
	if len(gaps) != 1 {
		t.Fatalf("gap events = %+v", gaps)
	}
	g := gaps[0]
	if g.Severity != "info" || !g.StartedAt.Equal(last) || !g.ClearedAt.Equal(clk.now()) ||
		g.Text != "Checks paused (the Mac was asleep or gateway42 was busy)" {
		t.Errorf("gap = %+v", g)
	}
	// A tick on time afterwards records no gap.
	clk.advance(15 * time.Second)
	m.Tick(context.Background())
	if n := len(fs.find(alert.KeyGap, alert.SubjectGateway)); n != 1 {
		t.Errorf("gap events after a punctual tick = %d, want 1", n)
	}
}

func TestFirstTickAfterRestartUsesLastSampleAt(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	last := t0.Add(-time.Hour)
	fs.last = last
	mem := fs.seed(store.AlertEvent{Key: "memory", Subject: "host", Severity: "warning", Peak: "warning", Text: "m", StartedAt: last.Add(-time.Hour)})
	m := newMon(fs, b, clk)
	m.Tick(context.Background())

	gaps := fs.find(alert.KeyGap, alert.SubjectGateway)
	if len(gaps) != 1 || gaps[0].Text != "gateway42 was not running" || !gaps[0].StartedAt.Equal(last) || !gaps[0].ClearedAt.Equal(t0) {
		t.Fatalf("gap = %+v", gaps)
	}
	got := fs.find("memory", "host")
	if len(got) != 1 || got[0].ID != mem.ID || got[0].Ended != store.EndedGatewayStopped || !got[0].ClearedAt.Equal(last) {
		t.Errorf("memory event = %+v, want closed gateway42-stopped at the last sample", got)
	}
}

func TestRemovedEngineClosesItsAlerts(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	old := fs.seed(store.AlertEvent{Key: alert.KeyEngineDown, Subject: "engine:7", Severity: "warning", Peak: "warning", Text: "Box is not answering", StartedAt: t0.Add(-time.Minute)})
	m := newMon(fs, b, clk)
	m.Tick(context.Background())
	got := fs.find(alert.KeyEngineDown, "engine:7")
	if len(got) != 1 || got[0].ID != old.ID || got[0].Ended != store.EndedEngineRemoved {
		t.Fatalf("engine:7 events = %+v, want the one closed as engine-removed", got)
	}
	for _, e := range fs.events {
		if e.Subject == "engine:7" && e.ID != old.ID {
			t.Errorf("new event for a removed engine: %+v", e)
		}
	}
}

func TestSlowReadsEveryFourthTick(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	m := newMon(fs, b, clk)
	tickEvery(m, clk, 4)
	if b.supCalls != 1 || b.quotaCalls != 1 {
		t.Fatalf("after 4 ticks: supervisor probes %d, quota reads %d; want 1 and 1", b.supCalls, b.quotaCalls)
	}
	clk.advance(15 * time.Second)
	m.Tick(context.Background())
	if b.supCalls != 2 || b.quotaCalls != 2 {
		t.Errorf("after 5 ticks: supervisor probes %d, quota reads %d; want 2 and 2", b.supCalls, b.quotaCalls)
	}
}

func TestSupervisorConflictRaisesAndStaysBetweenProbes(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	b.sup[1] = &host.Service{Brew: host.Supervisor{Loaded: true}, Agent: host.Supervisor{Loaded: true}}
	m := newMon(fs, b, clk)
	tickEvery(m, clk, 2) // probe on tick 1 only
	got := fs.find(alert.KeySupervisors, "engine:1")
	if len(got) != 1 || !got[0].ClearedAt.IsZero() {
		t.Fatalf("supervisors events = %+v, want one open through the unprobed tick", got)
	}
	if s := m.Latest(); s.Engines[0].Supervisor == nil || !s.Engines[0].Supervisor.Conflict() {
		t.Errorf("Latest() lost the last probe: %+v", s.Engines[0].Supervisor)
	}
}

func TestAdminStopSurvivesRestartAndClearsOnRunning(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	first := newMon(fs, b, clk)
	first.RecordAdminStop(1)

	b.set(1, down())
	m := newMon(fs, b, clk) // gateway42 restarted
	tickEvery(m, clk, 3)
	if got := fs.find(alert.KeyEngineDown, "engine:1"); len(got) != 0 {
		t.Errorf("a stopped engine raised engine-down: %+v", got)
	}
	got := fs.find(alert.KeyEngineStopped, "engine:1")
	if len(got) != 1 || got[0].Severity != "warning" || got[0].Text != "oMLX is stopped (by the admin, 10:00)" {
		t.Fatalf("engine-stopped = %+v", got)
	}
	if fs.engines[len(fs.engines)-1].State != "stopped" {
		t.Errorf("sample state = %q, want stopped", fs.engines[len(fs.engines)-1].State)
	}

	b.set(1, running())
	clk.advance(15 * time.Second)
	m.Tick(context.Background())
	var stops map[int]string
	raw, _, _ := fs.Setting(adminStopsKey)
	if err := json.Unmarshal([]byte(raw), &stops); err != nil {
		t.Fatalf("admin stops setting %q: %v", raw, err)
	}
	if _, ok := stops[1]; ok {
		t.Errorf("admin stops still list engine 1 after it runs again: %v", stops)
	}
	if got := fs.find(alert.KeyEngineStopped, "engine:1"); got[0].Ended != store.EndedCleared {
		t.Errorf("engine-stopped after the start = %+v, want cleared", got[0])
	}
}

func TestClearAdminStop(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	m := newMon(fs, b, clk)
	m.RecordAdminStop(1)
	m.RecordAdminStop(2)
	m.ClearAdminStop(1)
	raw, _, _ := fs.Setting(adminStopsKey)
	var stops map[int]string
	if err := json.Unmarshal([]byte(raw), &stops); err != nil || len(stops) != 1 || stops[2] == "" {
		t.Errorf("admin stops = %q (%v), want only engine 2", raw, err)
	}
}

func TestThresholdsComeFromSettings(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	fs.settings[ThresholdsKey] = `{"mem_warn_pct":50}`
	b.host.MemUsed = 60
	m := newMon(fs, b, clk)
	m.Tick(context.Background())
	got := fs.find("memory", "host")
	if len(got) != 1 || got[0].Severity != "warning" {
		t.Fatalf("memory events = %+v, want a warning at 60%% with the limit at 50", got)
	}
	if th := LoadThresholds(fs); th.MemWarnPct != 50 || th.MemCritPct != 95 || th.DiskWarnPct != 95 {
		t.Errorf("LoadThresholds = %+v, want stored warn over the defaults", th)
	}
	fs.settings[ThresholdsKey] = `not json`
	if th := LoadThresholds(fs); th != alert.Defaults() {
		t.Errorf("LoadThresholds on bad JSON = %+v, want the defaults", th)
	}
	if err := SaveThresholds(fs, alert.Thresholds{MemWarnPct: 70, MemCritPct: 80, DiskWarnPct: 90, DownAfter: 3, StallAfter: 4, EngineCritAfterHours: 2, QuotaWarnPct: 75}); err != nil {
		t.Fatal(err)
	}
	if th := LoadThresholds(fs); th.MemWarnPct != 70 || th.EngineCritAfterHours != 2 || th.QuotaWarnPct != 75 {
		t.Errorf("saved thresholds read back as %+v", th)
	}
}

func TestOverlappingTickReturnsAtOnce(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	b.hostGate, b.hostIn = make(chan struct{}), make(chan struct{})
	m := newMon(fs, b, clk)
	done := make(chan struct{})
	go func() { m.Tick(context.Background()); close(done) }()
	<-b.hostIn // the first tick is reading the host

	second := make(chan struct{})
	go func() { m.Tick(context.Background()); close(second) }()
	select {
	case <-second:
	case <-time.After(2 * time.Second):
		t.Fatal("a tick that found another running did not return")
	}
	close(b.hostGate)
	<-done
	if fs.saves != 1 {
		t.Errorf("saves = %d, want 1", fs.saves)
	}
}

func TestSaveFailureShowsAsAlert(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	m := newMon(fs, b, clk)
	m.Tick(context.Background())

	fs.mu.Lock()
	fs.failSave = errors.New("disk I/O error")
	fs.mu.Unlock()
	b.set(1, down())
	clk.advance(15 * time.Second)
	m.Tick(context.Background())
	clk.advance(15 * time.Second)
	m.Tick(context.Background()) // engine-down fires, but cannot be saved
	snap := m.Latest()
	var storage *store.AlertEvent
	for i, e := range snap.Open {
		if e.Key == KeyStorage {
			storage = &snap.Open[i]
		}
	}
	if storage == nil || storage.Severity != "critical" || storage.Subject != alert.SubjectGateway ||
		storage.Text != "gateway42 cannot save its readings: disk I/O error" || !storage.StartedAt.Equal(t0.Add(15*time.Second)) {
		t.Fatalf("Latest().Open = %+v, want the storage alert from the first failed save", snap.Open)
	}
	if !strings.Contains(openKeys(snap), "engine-down/engine:1/critical") {
		t.Errorf("the unsaved engine-down is missing from the page's view: %q", openKeys(snap))
	}

	fs.mu.Lock()
	fs.failSave = nil
	fs.mu.Unlock()
	clk.advance(15 * time.Second)
	m.Tick(context.Background())
	if strings.Contains(openKeys(m.Latest()), KeyStorage) {
		t.Errorf("storage alert still open after a good save: %q", openKeys(m.Latest()))
	}
	if got := fs.find(alert.KeyEngineDown, "engine:1"); len(got) != 1 || !got[0].ClearedAt.IsZero() {
		t.Errorf("engine-down in the store after recovery = %+v, want one open", got)
	}
}

type recordingSink struct {
	mu    sync.Mutex
	diffs []store.AlertDiff
}

func (r *recordingSink) AlertsChanged(d store.AlertDiff) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.diffs = append(r.diffs, d)
}

func TestSinksGetSavedDiffsOnly(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	sink := &recordingSink{}
	m := newMon(fs, b, clk, sink)
	tickEvery(m, clk, 2) // nothing wrong: no diffs
	if len(sink.diffs) != 0 {
		t.Fatalf("empty diffs were sent: %+v", sink.diffs)
	}
	b.host.MemUsed = 92
	clk.advance(15 * time.Second)
	m.Tick(context.Background())
	if len(sink.diffs) != 1 || len(sink.diffs[0].Opened) != 1 || sink.diffs[0].Opened[0].Key != "memory" {
		t.Fatalf("sink got %+v, want one diff opening memory", sink.diffs)
	}
	fs.mu.Lock()
	fs.failSave = errors.New("full")
	fs.mu.Unlock()
	b.host.MemUsed = 40
	clk.advance(15 * time.Second)
	m.Tick(context.Background())
	if len(sink.diffs) != 1 {
		t.Errorf("a diff that failed to save reached the sink: %+v", sink.diffs)
	}
}

func TestRunTicksAtOnceAndStopsOnCancel(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	m := newMon(fs, b, clk)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { m.Run(ctx); close(stopped) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		fs.mu.Lock()
		n, prunes := fs.saves, append([]string(nil), fs.prunes...)
		fs.mu.Unlock()
		if n >= 1 && len(prunes) >= 1 {
			if prunes[0] != "7/90" {
				t.Errorf("prune = %s, want 7/90", prunes[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Run did not tick and prune at once")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}
