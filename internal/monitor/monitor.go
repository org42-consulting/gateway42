// Package monitor watches the box in the background. Every tick it reads the
// Mac and every engine, applies the alert rules, records the samples and the
// changes to the alert timeline in one write, and keeps the latest readings in
// memory for the pages. It never sits on the request path: pages read
// Latest() and the store, never an engine.
package monitor

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"gateway42/internal/alert"
	"gateway42/internal/engine"
	"gateway42/internal/host"
	"gateway42/internal/store"
)

// EngineReading is one engine's live reading.
type EngineReading struct {
	State               string // "running", "down", "auth"; "" = could not tell
	Active, Waiting     int    // negative = unknown
	TotalRequests       int64  // completed since the engine started; negative = unknown
	MemUsed, MemCeiling int64  // model memory, bytes; negative = unknown
	Pressure            string // oMLX's memory-pressure level; "" = not reported
	Models              int    // loaded models; negative = unknown
	ImageModel          string // the image engine's model, loaded or loading; "" = not reported
}

// Sources is where a tick's readings come from. Each source must give up when
// its context ends: a tick reads under one deadline.
type Sources struct {
	Engines         func() []engine.Config
	ReadEngine      func(ctx context.Context, c engine.Config) EngineReading
	ReadHost        func(ctx context.Context) host.Reading
	ProbeSupervisor func(ctx context.Context, c engine.Config) *host.Service // nil = not managed on this Mac
	Quotas          func() ([]store.QuotaUsage, error)
}

// Store is the part of the store the monitor uses.
type Store interface {
	SaveTick(h *store.HostSample, es []store.EngineSample, d store.AlertDiff) error
	LastSampleAt() (time.Time, bool, error)
	OpenAlertEvents() ([]store.AlertEvent, error)
	Setting(key string) (string, bool, error)
	SetSetting(key, value string) error
	PruneMonitor(now time.Time, sampleDays, eventDays int) (int64, error)
}

// Sink is where alert changes go once saved: the seam for a later email or
// webhook sender. None is configured in phase 1; the page reads the store and
// Latest() instead.
type Sink interface{ AlertsChanged(d store.AlertDiff) }

// Options configure a Monitor.
type Options struct {
	Sources    Sources
	Store      Store
	Interval   time.Duration // < 5 s is raised to 5 s
	SampleDays int           // samples kept; 0 = forever
	Now        func() time.Time
	Sinks      []Sink
}

const (
	// EventDays is how long ended alert events are kept.
	EventDays = 90
	// slowEvery: supervisors (brew services is slow) and quotas are read on
	// every slowEvery-th tick, starting with the first.
	slowEvery     = 4
	ThresholdsKey = "alert_thresholds"
	adminStopsKey = "monitor_admin_stops"
	// KeyStorage is the in-memory alert for a monitor that cannot save.
	KeyStorage = "storage"

	minInterval = 5 * time.Second
	// stopGrace is how long an engine stopped from the page may go on
	// answering: oMLX finishes its requests before it goes.
	stopGrace = 2 * time.Minute
)

// EngineStatus is one engine as the last tick saw it.
type EngineStatus struct {
	Config               engine.Config
	Reading              EngineReading
	DownSince, StoppedAt time.Time
	StartingSince        time.Time     // started from the page and not answering yet; zero = not
	Supervisor           *host.Service // last probe; nil when never probed or not on this Mac
}

// Snapshot is the latest tick, for the pages.
type Snapshot struct {
	At      time.Time // zero = no tick yet
	Host    host.Reading
	HasHost bool
	Engines []EngineStatus // in Sources.Engines() order
	Open    []store.AlertEvent
}

// engineState is what the monitor carries from tick to tick for one engine.
type engineState struct {
	fails      int
	downSince  time.Time
	stall      alert.Stall
	waitStreak int
	calm       int // good pressure reads in a row
	supervisor *host.Service
}

// pause is a stretch in which nothing was checked.
type pause struct {
	from, to time.Time
	text     string
}

// Monitor runs the ticks. Create it with New.
type Monitor struct {
	o        Options
	interval time.Duration
	now      func() time.Time

	running chan struct{} // holds one token while a tick runs

	// Owned by the running tick.
	ticks       int
	lastTick    time.Time
	resumed     bool // the last run's final sample was looked up
	engines     map[int]*engineState
	thermalCalm int
	failedSince time.Time // first failed save of the current streak
	pause       *pause    // not saved yet

	stopsMu sync.Mutex // admin-stops read-modify-write

	startMu  sync.Mutex
	starting map[int]startWindow // engines started from the page, still loading

	mu   sync.RWMutex
	snap Snapshot
}

// New makes a Monitor; Run starts it.
func New(o Options) *Monitor {
	m := &Monitor{o: o, interval: o.Interval, running: make(chan struct{}, 1), engines: map[int]*engineState{},
		starting: map[int]startWindow{}}
	if m.interval < minInterval {
		m.interval = minInterval
	}
	clock := o.Now
	if clock == nil {
		clock = time.Now
	}
	// Wall-clock times only: the monotonic clock stands still while the Mac
	// sleeps, so with it a night asleep would measure as one tick.
	m.now = func() time.Time { return clock().Round(0) }
	return m
}

// Interval is the time between ticks.
func (m *Monitor) Interval() time.Duration { return m.interval }

// Latest is the newest snapshot; At is zero before the first tick.
func (m *Monitor) Latest() Snapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.snap
}

// Run ticks now and then every Interval, and prunes old history now and then
// hourly, until ctx is done.
func (m *Monitor) Run(ctx context.Context) {
	m.Tick(ctx)
	m.prune()
	tick := time.NewTicker(m.interval)
	defer tick.Stop()
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			m.Tick(ctx)
		case <-prune.C:
			m.prune()
		}
	}
}

func (m *Monitor) prune() {
	n, err := m.o.Store.PruneMonitor(m.now(), m.o.SampleDays, EventDays)
	if err != nil {
		slog.Warn("monitor: prune", "err", err)
	} else if n > 0 {
		slog.Info("monitor: pruned old history", "rows", n)
	}
}

// reading is one tick's raw readings.
type reading struct {
	host     host.Reading
	hasHost  bool
	engines  []EngineReading
	probed   bool
	sups     []*host.Service
	quotas   []store.QuotaUsage
	quotasOK bool
}

func (m *Monitor) read(ctx context.Context, cfgs []engine.Config, slow bool) reading {
	ctx, cancel := context.WithTimeout(ctx, m.interval-time.Second)
	defer cancel()
	src := m.o.Sources
	r := reading{engines: make([]EngineReading, len(cfgs)), sups: make([]*host.Service, len(cfgs))}
	var wg sync.WaitGroup
	if src.ReadHost != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.host, r.hasHost = src.ReadHost(ctx), true
		}()
	}
	for i, c := range cfgs {
		if src.ReadEngine != nil {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r.engines[i] = src.ReadEngine(ctx, c)
			}()
		}
		if slow && src.ProbeSupervisor != nil {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r.sups[i] = src.ProbeSupervisor(ctx, c)
			}()
		}
	}
	r.probed = slow && src.ProbeSupervisor != nil
	if slow && src.Quotas != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q, err := src.Quotas()
			if err != nil {
				slog.Warn("monitor: quotas", "err", err)
				return
			}
			r.quotas, r.quotasOK = q, true
		}()
	}
	wg.Wait()
	return r
}

// Tick takes one round of readings and records it. A tick that finds the
// previous one still running returns at once.
func (m *Monitor) Tick(ctx context.Context) {
	select {
	case m.running <- struct{}{}:
		defer func() { <-m.running }()
		m.tick(ctx)
	default:
	}
}

// Refresh is Tick for a caller that needs readings from after its call: it
// waits for a running tick, then takes its own round, unless ctx ends first.
func (m *Monitor) Refresh(ctx context.Context) {
	select {
	case m.running <- struct{}{}:
		defer func() { <-m.running }()
		m.tick(ctx)
	case <-ctx.Done():
	}
}

func (m *Monitor) tick(ctx context.Context) {
	now := m.now()
	m.notePause(now)
	th := LoadThresholds(m.o.Store)
	stops := m.loadStops()
	var cfgs []engine.Config
	if m.o.Sources.Engines != nil {
		cfgs = m.o.Sources.Engines()
	}
	slow := m.ticks%slowEvery == 0
	m.ticks++
	rd := m.read(ctx, cfgs, slow)

	// Carry each engine's state forward and build the rules' input.
	ids := make(map[int]bool, len(cfgs))
	in := alert.Input{Now: now, QuotasRead: rd.quotasOK}
	if rd.hasHost {
		h := rd.host
		in.Host = &h
		m.thermalCalm = alert.Calm(m.thermalCalm, h.Thermal)
		in.ThermalCalm = m.thermalCalm
	}
	for _, q := range rd.quotas {
		in.Quotas = append(in.Quotas, alert.Quota{Client: q.Name, Limit: q.Limit, Used: q.Used})
	}
	statuses := make([]EngineStatus, len(cfgs))
	samples := make([]store.EngineSample, 0, len(cfgs))
	for i, c := range cfgs {
		ids[c.ID] = true
		st := m.engines[c.ID]
		if st == nil {
			st = &engineState{}
			m.engines[c.ID] = st
		}
		r := rd.engines[i]
		st.calm = alert.Calm(st.calm, r.Pressure)
		wasDown := !st.downSince.IsZero()
		switch r.State {
		case "running", "auth":
			st.fails, st.downSince = 0, time.Time{}
		case "down":
			st.fails++
			if st.downSince.IsZero() {
				st.downSince = now
			}
		}
		switch {
		case r.State == "running" && r.Waiting >= 0 && r.TotalRequests >= 0:
			st.waitStreak = st.stall.Observe(r.TotalRequests, r.Waiting)
		case r.State == "down" || r.State == "auth":
			st.stall, st.waitStreak = alert.Stall{}, 0
		}
		// A probe without an answer keeps the last one that had one.
		probed := rd.probed && (rd.sups[i] == nil || !rd.sups[i].Unread)
		if probed || (rd.probed && st.supervisor == nil) {
			st.supervisor = rd.sups[i]
		}
		stoppedAt := stops[c.ID]
		if !stoppedAt.IsZero() && r.State == "running" && (wasDown || now.Sub(stoppedAt) > stopGrace) {
			m.ClearAdminStop(c.ID)
			stoppedAt = time.Time{}
		}
		start := m.startingFor(c.ID, r.State, now)

		in.Engines = append(in.Engines, alert.Engine{
			Subject: alert.EngineSubject(c.ID), Name: c.Name, CriticalWhenDown: engine.KindOf(c.Type).CriticalWhenDown,
			State: r.State, Fails: st.fails, DownSince: st.downSince, StoppedAt: stoppedAt,
			StartingSince: start.since, StartingUntil: start.until,
			Pressure: r.Pressure, PressureCalm: st.calm, Waiting: r.Waiting, WaitStreak: st.waitStreak,
			Supervisor: toAlertSupervisor(rd.sups[i], host.PortOf(c.BaseURL)), SupervisorProbed: probed,
		})
		statuses[i] = EngineStatus{Config: c, Reading: r, DownSince: st.downSince, StoppedAt: stoppedAt,
			StartingSince: start.since, Supervisor: st.supervisor}

		state := r.State
		switch {
		case !start.since.IsZero() && state == "down":
			state = "starting"
		case !stoppedAt.IsZero() && state == "down":
			state = "stopped"
		}
		samples = append(samples, store.EngineSample{At: now, EngineID: c.ID, State: state,
			Active: r.Active, Waiting: r.Waiting, TotalRequests: r.TotalRequests,
			MemUsed: r.MemUsed, MemCeiling: r.MemCeiling, Pressure: r.Pressure})
	}
	for id := range m.engines {
		if !ids[id] {
			delete(m.engines, id)
		}
	}

	var hostSample *store.HostSample
	if rd.hasHost {
		h := rd.host
		hostSample = &store.HostSample{At: now, CPUPct: h.CPUPct, GPUPct: h.GPUPct, MemUsed: h.MemUsed,
			MemTotal: h.MemTotal, DiskUsed: h.DiskUsed, DiskTotal: h.DiskTotal, Thermal: h.Thermal}
	}

	snap := Snapshot{At: now, Host: rd.host, HasHost: rd.hasHost, Engines: statuses}
	open, err := m.o.Store.OpenAlertEvents()
	if err != nil {
		m.saveFailed(now, err)
		snap.Open = append(m.Latest().openSaved(), m.storageEvent(err))
		m.lastTick = now
		m.publish(snap)
		return
	}

	if m.pause == nil { // after a pause nothing carries over
		in.Open = make(map[alert.Family]bool, len(open))
		for _, e := range open {
			in.Open[alert.Family{Key: e.Key, Subject: e.Subject}] = true
		}
	}
	d := m.diff(open, alert.Evaluate(in, th), ids, now)
	if err := m.o.Store.SaveTick(hostSample, samples, d); err != nil {
		m.saveFailed(now, err)
		snap.Open = append(applyDiff(open, d), m.storageEvent(err))
	} else {
		if !m.failedSince.IsZero() {
			slog.Info("monitor: saving readings again")
		}
		m.failedSince, m.pause = time.Time{}, nil
		if !d.Empty() {
			for _, s := range m.o.Sinks {
				s.AlertsChanged(d)
			}
		}
		if fresh, err := m.o.Store.OpenAlertEvents(); err == nil {
			snap.Open = fresh
		} else {
			snap.Open = applyDiff(open, d)
		}
	}
	m.lastTick = now
	m.publish(snap)
}

// notePause remembers a stretch of more than three intervals without a check,
// until a tick that can be saved puts it in the history. The first tick looks
// back to the last run's final sample, and tries again if that cannot be read.
func (m *Monitor) notePause(now time.Time) {
	last, to, text := m.lastTick, now, "Checks paused (the Mac was asleep or gateway42 was busy)"
	if !m.resumed {
		t, ok, err := m.o.Store.LastSampleAt()
		if err != nil {
			return
		}
		m.resumed = true
		if !ok {
			return
		}
		last, text = t, "gateway42 was not running"
		if !m.failedSince.IsZero() {
			to = m.failedSince // it runs since then; saving failed
		}
	}
	if to.Sub(last) <= 3*m.interval {
		return
	}
	if m.pause != nil {
		m.pause.to = to
		return
	}
	m.pause = &pause{from: last, to: to, text: text}
}

// diff is what the tick changes in the history. After a pause every open
// event ends where the pause began, as "gateway42-stopped", an event records
// the pause, and whatever is wrong now opens afresh. After a stretch of failed
// saves an event says that the history has a hole there.
func (m *Monitor) diff(open []store.AlertEvent, res alert.Result, ids map[int]bool, now time.Time) store.AlertDiff {
	var d store.AlertDiff
	if m.pause == nil {
		d = diffAlerts(open, res, ids, now)
	} else {
		for _, e := range open {
			d.Closed = append(d.Closed, ended(e, m.pause.from, store.EndedGatewayStopped))
		}
		d.Opened = append(d.Opened, past(alert.KeyGap, alert.Info, m.pause.text, m.pause.from, m.pause.to))
		for _, a := range res.Alerts {
			d.Opened = append(d.Opened, opened(a, now))
		}
	}
	if !m.failedSince.IsZero() {
		d.Opened = append(d.Opened, past(KeyStorage, alert.Critical,
			"gateway42 could not save its readings; alerts from this time may be missing", m.failedSince, now))
	}
	return d
}

// past is an event about gateway42 itself that is over when it is recorded.
func past(key string, sev alert.Severity, text string, from, to time.Time) store.AlertEvent {
	return store.AlertEvent{Key: key, Subject: alert.SubjectGateway, Severity: sev.String(), Peak: sev.String(),
		Text: text, StartedAt: from, ClearedAt: to, Ended: store.EndedCleared}
}

func (m *Monitor) saveFailed(now time.Time, err error) {
	if m.failedSince.IsZero() {
		m.failedSince = now
	}
	slog.Error("monitor: cannot save readings", "err", err)
}

func (m *Monitor) storageEvent(err error) store.AlertEvent {
	crit := alert.Critical.String()
	return store.AlertEvent{Key: KeyStorage, Subject: alert.SubjectGateway, Severity: crit, Peak: crit,
		Text: "gateway42 cannot save its readings: " + err.Error(), StartedAt: m.failedSince}
}

// openSaved is the snapshot's open list without the in-memory storage alert.
func (s Snapshot) openSaved() []store.AlertEvent {
	var out []store.AlertEvent
	for _, e := range s.Open {
		if e.Key != KeyStorage {
			out = append(out, e)
		}
	}
	return out
}

func (m *Monitor) publish(s Snapshot) {
	m.mu.Lock()
	m.snap = s
	m.mu.Unlock()
}

func toAlertSupervisor(svc *host.Service, port int) *alert.Supervisor {
	if svc == nil {
		return nil
	}
	s := &alert.Supervisor{Conflict: svc.Conflict(), Port: port}
	if s.Conflict {
		s.Which = svc.ConflictNames()
	}
	if svc.ForeignPort() {
		s.PortOwner, s.PortPID = svc.PortOwner, svc.PortPID
		if s.PortOwner == "" {
			s.PortOwner = "a process"
		}
	}
	if !s.Conflict && s.PortOwner == "" {
		return nil
	}
	return s
}

// ── thresholds ───────────────────────────────────────────────────────────────

// LoadThresholds reads the alert thresholds from the settings, over the
// defaults; anything unreadable gives the defaults.
func LoadThresholds(st Store) alert.Thresholds {
	t := alert.Defaults()
	raw, ok, err := st.Setting(ThresholdsKey)
	if err != nil || !ok || raw == "" {
		return t
	}
	if err := json.Unmarshal([]byte(raw), &t); err != nil {
		slog.Warn("monitor: alert thresholds unreadable, using the defaults", "err", err)
		return alert.Defaults()
	}
	return t.Resolve()
}

// SaveThresholds stores the alert thresholds; the next tick uses them.
func SaveThresholds(st Store, t alert.Thresholds) error {
	b, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return st.SetSetting(ThresholdsKey, string(b))
}

// ── starting ─────────────────────────────────────────────────────────────────

// startWindow is a start from the page: since when, and how long it may take.
type startWindow struct{ since, until time.Time }

// RecordStarting notes that an engine was started from the page at since and
// may take until until to answer: not answering meanwhile is not an outage.
// It is kept in memory only; after a gateway42 restart the usual rules apply.
func (m *Monitor) RecordStarting(engineID int, since, until time.Time) {
	m.startMu.Lock()
	m.starting[engineID] = startWindow{since: since.Round(0), until: until.Round(0)}
	m.startMu.Unlock()
	slog.Info("monitor: engine starting", "engine_id", engineID, "until", until.Format(time.RFC3339))
}

// ClearStarting forgets a start: it answered, failed or gave up.
func (m *Monitor) ClearStarting(engineID int) {
	m.startMu.Lock()
	delete(m.starting, engineID)
	m.startMu.Unlock()
}

// startingFor is engine id's start this tick, forgotten once the engine runs
// or its time is up; zero when there is none.
func (m *Monitor) startingFor(id int, state string, now time.Time) startWindow {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	w, ok := m.starting[id]
	if !ok {
		return startWindow{}
	}
	if state == "running" || !now.Before(w.until) {
		delete(m.starting, id)
		return startWindow{}
	}
	return w
}

// ── admin stops ──────────────────────────────────────────────────────────────

// RecordAdminStop notes that the admin stopped an engine from the page, so a
// down reading is "stopped by the admin", not an outage. It survives restarts.
func (m *Monitor) RecordAdminStop(engineID int) {
	at := m.now()
	m.editStops(func(s map[int]string) bool {
		s[engineID] = at.Format(time.RFC3339)
		return true
	})
	slog.Info("monitor: engine stopped by the admin", "engine_id", engineID)
}

// ClearAdminStop forgets an admin stop: the engine was started again.
func (m *Monitor) ClearAdminStop(engineID int) {
	cleared := false
	m.editStops(func(s map[int]string) bool {
		if _, ok := s[engineID]; !ok {
			return false
		}
		delete(s, engineID)
		cleared = true
		return true
	})
	if cleared {
		slog.Info("monitor: admin stop cleared", "engine_id", engineID)
	}
}

func (m *Monitor) readStops() map[int]string {
	s := map[int]string{}
	raw, ok, err := m.o.Store.Setting(adminStopsKey)
	if err != nil || !ok || raw == "" {
		return s
	}
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		slog.Warn("monitor: admin stops unreadable", "err", err)
		return map[int]string{}
	}
	return s
}

func (m *Monitor) editStops(fn func(map[int]string) bool) {
	m.stopsMu.Lock()
	defer m.stopsMu.Unlock()
	s := m.readStops()
	if !fn(s) {
		return
	}
	b, err := json.Marshal(s)
	if err == nil {
		err = m.o.Store.SetSetting(adminStopsKey, string(b))
	}
	if err != nil {
		slog.Warn("monitor: cannot save admin stops", "err", err)
	}
}

func (m *Monitor) loadStops() map[int]time.Time {
	m.stopsMu.Lock()
	raw := m.readStops()
	m.stopsMu.Unlock()
	out := make(map[int]time.Time, len(raw))
	for id, v := range raw {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			out[id] = t
		}
	}
	return out
}
