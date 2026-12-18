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
	failLast error // LastSampleAt's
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
	if f.failLast != nil {
		return time.Time{}, false, f.failLast
	}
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

// ── saving fails for a while ─────────────────────────────────────────────────

func (f *fakeStore) breakSaving(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failSave = err
}

func TestSaveFailureIsInTheHistoryAfterwards(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	m := newMon(fs, b, clk)
	tickEvery(m, clk, 2)

	fs.breakSaving(errors.New("disk I/O error"))
	clk.advance(15 * time.Second)
	from := clk.now()
	b.set(1, down()) // an outage that comes and goes while nothing is saved
	tickEvery(m, clk, 10)
	b.set(1, running())
	clk.advance(15 * time.Second)
	m.Tick(context.Background())

	fs.breakSaving(nil)
	clk.advance(15 * time.Second)
	m.Tick(context.Background())
	got := fs.find(KeyStorage, alert.SubjectGateway)
	if len(got) != 1 || got[0].Severity != "critical" || !got[0].StartedAt.Equal(from) || !got[0].ClearedAt.Equal(clk.now()) ||
		got[0].Ended != store.EndedCleared ||
		got[0].Text != "gateway42 could not save its readings; alerts from this time may be missing" {
		t.Fatalf("storage events after recovery = %+v, want one closed event from %v", got, from)
	}
	if gaps := fs.find(alert.KeyGap, alert.SubjectGateway); len(gaps) != 0 {
		t.Errorf("checks ran all along, but a pause was recorded: %+v", gaps)
	}

	clk.advance(15 * time.Second)
	m.Tick(context.Background())
	if n := len(fs.find(KeyStorage, alert.SubjectGateway)); n != 1 {
		t.Errorf("storage events one good tick later = %d, want still 1", n)
	}
}

func TestGapSurvivesAFailedSave(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	b.set(1, down())
	m := newMon(fs, b, clk)
	tickEvery(m, clk, 2) // engine-down opens
	last := clk.now()

	clk.advance(8 * time.Hour)
	woke := clk.now()
	fs.breakSaving(errors.New("database is locked"))
	m.Tick(context.Background())
	fs.breakSaving(nil)
	clk.advance(15 * time.Second)
	m.Tick(context.Background())

	gaps := fs.find(alert.KeyGap, alert.SubjectGateway)
	if len(gaps) != 1 || !gaps[0].StartedAt.Equal(last) || !gaps[0].ClearedAt.Equal(woke) {
		t.Fatalf("gap events = %+v, want one from %v to %v", gaps, last, woke)
	}
	if downs := fs.find(alert.KeyEngineDown, "engine:1"); len(downs) != 2 ||
		downs[0].Ended != store.EndedGatewayStopped || !downs[0].ClearedAt.Equal(last) || !downs[1].ClearedAt.IsZero() {
		t.Errorf("engine-down events = %+v, want the old one ended at the last check and a new one open", downs)
	}
}

func TestRestartGapSurvivesAFailedRead(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	last := t0.Add(-time.Hour)
	fs.last = last
	fs.failLast = errors.New("database is locked")
	m := newMon(fs, b, clk)
	fs.breakSaving(errors.New("database is locked"))
	m.Tick(context.Background())
	fs.failLast = nil
	fs.breakSaving(nil)
	clk.advance(15 * time.Second)
	m.Tick(context.Background())
	gaps := fs.find(alert.KeyGap, alert.SubjectGateway)
	if len(gaps) != 1 || gaps[0].Text != "gateway42 was not running" || !gaps[0].StartedAt.Equal(last) || !gaps[0].ClearedAt.Equal(t0) {
		t.Errorf("gap events = %+v, want \"gateway42 was not running\" from %v to %v", gaps, last, t0)
	}
}

func TestQuickRestartKeepsContinuingAlertsOpen(t *testing.T) {
	stalled := running()
	stalled.Waiting = 2
	for _, c := range []struct {
		name, key string
		reading   EngineReading
	}{{"outage", alert.KeyEngineDown, down()}, {"stall", alert.KeyStall, stalled}} {
		t.Run(c.name, func(t *testing.T) {
			fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
			b.set(1, c.reading)
			tickEvery(newMon(fs, b, clk), clk, 6)
			clk.advance(20 * time.Second) // an update of gateway42
			tickEvery(newMon(fs, b, clk), clk, 6)
			if got := fs.find(c.key, "engine:1"); len(got) != 1 || !got[0].ClearedAt.IsZero() {
				t.Errorf("%s events = %+v, want one, still open", c.key, got)
			}
		})
	}
}

// oMLX finishes its requests before it goes: for a while after the stop it
// still answers, and that must not count as "started again".
func TestAdminStopOutlivesDraining(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	m := newMon(fs, b, clk)
	tickEvery(m, clk, 2)
	m.RecordAdminStop(1)
	clk.advance(15 * time.Second)
	tickEvery(m, clk, 3) // still answering
	b.set(1, down())
	clk.advance(15 * time.Second)
	tickEvery(m, clk, 4)
	if got := fs.find(alert.KeyEngineDown, "engine:1"); len(got) != 0 {
		t.Errorf("the admin's own stop is in the history as an outage: %+v", got)
	}
	if got := fs.find(alert.KeyEngineStopped, "engine:1"); len(got) != 1 {
		t.Errorf("engine-stopped events = %+v, want one", got)
	}
}

// An engine started outside the page while gateway42 was off is never seen
// down; its old stop must still go, or the next crash reads as the admin's.
func TestOldAdminStopClearsWhenRunning(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	newMon(fs, b, clk).RecordAdminStop(1)
	clk.advance(time.Hour)
	m := newMon(fs, b, clk)
	m.Tick(context.Background())
	b.set(1, down())
	clk.advance(15 * time.Second)
	tickEvery(m, clk, 2)
	if got := fs.find(alert.KeyEngineDown, "engine:1"); len(got) != 1 {
		t.Errorf("engine-down events = %+v, want the crash reported", got)
	}
}

// Refresh answers with readings taken after the call, also when a tick that
// read the box before it is still running.
func TestRefreshWaitsForTheRunningTick(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	b.set(1, down())
	gate := make(chan struct{})
	b.hostGate, b.hostIn = gate, make(chan struct{})
	m := newMon(fs, b, clk)
	go m.Tick(context.Background())
	<-b.hostIn
	time.Sleep(20 * time.Millisecond) // the running tick has read the engine: down
	b.mu.Lock()
	b.hostGate = nil
	b.mu.Unlock()
	b.set(1, running())

	done := make(chan struct{})
	go func() { m.Refresh(context.Background()); close(done) }()
	time.Sleep(20 * time.Millisecond)
	close(gate)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Refresh did not return")
	}
	if got := m.Latest().Engines[0].Reading.State; got != "running" {
		t.Errorf("after Refresh the monitor says %q, want running", got)
	}

	// A caller that gives up gets its answer at once.
	b.mu.Lock()
	b.hostGate, b.hostIn = make(chan struct{}), make(chan struct{})
	b.mu.Unlock()
	go m.Tick(context.Background())
	<-b.hostIn
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m.Refresh(ctx)
	close(b.hostGate)
}

// A probe that got no answer says nothing: it raises no alert, clears none,
// and does not take the Start button away.
func TestUnreadProbeChangesNothing(t *testing.T) {
	both := &host.Service{Brew: host.Supervisor{Kind: "brew", Loaded: true}, Agent: host.Supervisor{Kind: "launchd", Loaded: true}}
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	b.sup[1] = both
	m := newMon(fs, b, clk)
	tickEvery(m, clk, 1)

	// brew timed out: its pid is missing, so the port's owner looks foreign.
	b.mu.Lock()
	b.sup[1] = &host.Service{Agent: host.Supervisor{Kind: "launchd"}, PortOwner: "Python", PortPID: 4242, Unread: true}
	b.mu.Unlock()
	clk.advance(15 * time.Second)
	tickEvery(m, clk, 4) // the fourth probes again
	if b.supCalls != 2 {
		t.Fatalf("probes = %d, want 2", b.supCalls)
	}
	if got := fs.find(alert.KeyForeignPort, "engine:1"); len(got) != 0 {
		t.Errorf("an unread probe raised %+v", got)
	}
	if got := fs.find(alert.KeySupervisors, "engine:1"); len(got) != 1 || !got[0].ClearedAt.IsZero() {
		t.Errorf("supervisors events = %+v, want one, still open", got)
	}
	if got := m.Latest().Engines[0].Supervisor; got == nil || got.Active() == nil {
		t.Errorf("the last good probe is gone: %+v", got)
	}
}

func TestHoveringReadingIsOneEvent(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	m := newMon(fs, b, clk)
	set := func(mem int64, thermal, pressure string) {
		b.mu.Lock()
		b.host.MemUsed, b.host.Thermal = mem, thermal
		b.mu.Unlock()
		r := running()
		r.Pressure = pressure
		b.set(1, r)
	}
	for i := 0; i < 40; i++ {
		if i%2 == 0 {
			set(91, "warning", "soft")
		} else {
			set(89, "nominal", "ok")
		}
		m.Tick(context.Background())
		clk.advance(15 * time.Second)
	}
	families := []alert.Family{{Key: alert.KeyMemory, Subject: "host"}, {Key: alert.KeyThermal, Subject: "host"}, {Key: alert.KeyPressure, Subject: "engine:1"}}
	for _, f := range families {
		if got := fs.find(f.Key, f.Subject); len(got) != 1 {
			t.Errorf("%s: %d events in ten minutes of hovering, want 1", f.Key, len(got))
		}
	}
	set(60, "nominal", "ok")
	tickEvery(m, clk, 4)
	if s := openKeys(m.Latest()); s != "" {
		t.Errorf("a minute of good readings later %q is still open", s)
	}
}

func TestStartingIsKeptUntilItRuns(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	b.set(1, down())
	m := newMon(fs, b, clk)
	m.RecordStarting(1, t0.Add(-time.Minute), t0.Add(30*time.Minute)) // started a minute before
	tickEvery(m, clk, 3)
	if got := fs.find(alert.KeyEngineDown, "engine:1"); len(got) != 0 {
		t.Errorf("a starting engine raised engine-down: %+v", got)
	}
	if got := fs.find(alert.KeyEngineStarting, "engine:1"); len(got) != 1 || got[0].Text != "oMLX is starting (since 09:59)" {
		t.Fatalf("engine-starting = %+v", got)
	}
	if s := m.Latest().Engines[0]; !s.StartingSince.Equal(t0.Add(-time.Minute)) {
		t.Errorf("status starting since %v, want %v", s.StartingSince, t0.Add(-time.Minute))
	}
	if st := fs.engines[len(fs.engines)-1].State; st != "starting" {
		t.Errorf("sample state = %q, want starting", st)
	}

	b.set(1, running())
	clk.advance(15 * time.Second)
	m.Tick(context.Background())
	if s := m.Latest().Engines[0]; !s.StartingSince.IsZero() {
		t.Errorf("still starting after it runs: %v", s.StartingSince)
	}
	if got := fs.find(alert.KeyEngineStarting, "engine:1"); got[0].Ended != store.EndedCleared {
		t.Errorf("engine-starting after it runs = %+v, want cleared", got[0])
	}
}

func TestClearStarting(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: t0}
	b.set(1, down())
	m := newMon(fs, b, clk)
	m.RecordStarting(1, t0, t0.Add(30*time.Minute))
	m.ClearStarting(1)
	m.Tick(context.Background())
	if s := m.Latest().Engines[0]; !s.StartingSince.IsZero() {
		t.Errorf("starting after ClearStarting: %v", s.StartingSince)
	}
}
