package alert

import (
	"strings"
	"testing"
	"time"

	"gateway42/internal/host"
)

var now = time.Date(2027, 1, 15, 10, 0, 0, 0, time.Local)

func mac(mem, disk int64) *host.Reading {
	return &host.Reading{CPUPct: 5, GPUPct: 5, MemTotal: 100, MemUsed: mem, DiskTotal: 100, DiskUsed: disk, Thermal: "nominal"}
}

// oMLX is a local oMLX engine whose supervisors were probed and are fine.
func oMLX(state string, fails int) Engine {
	return Engine{Subject: EngineSubject(1), Name: "oMLX", CriticalWhenDown: true, State: state, Fails: fails,
		DownSince: now.Add(-time.Minute), SupervisorProbed: true}
}

func keys(r Result) string {
	var k []string
	for _, a := range r.Alerts {
		k = append(k, a.Key)
	}
	return strings.Join(k, ",")
}

func TestEvaluateRules(t *testing.T) {
	running := oMLX("running", 0)
	soft, hard, ok := running, running, running
	soft.Pressure, hard.Pressure, ok.Pressure = "soft", "hard", "ok"
	stall2, stall3 := running, running
	stall2.Waiting, stall2.WaitStreak = 1, 2
	stall3.Waiting, stall3.WaitStreak = 2, 3
	unknownMac := &host.Reading{CPUPct: -1, GPUPct: -1, MemTotal: -1, MemUsed: -1, DiskTotal: -1, DiskUsed: -1}
	hot := &host.Reading{CPUPct: -1, GPUPct: -1, MemTotal: -1, MemUsed: -1, DiskTotal: -1, DiskUsed: -1, Thermal: "warning"}
	worst := oMLX("down", 5)

	cases := []struct {
		name string
		in   Input
		want string
		sev  map[string]Severity
	}{
		{"healthy", Input{Host: mac(50, 50), Engines: []Engine{running}, QuotasRead: true}, "", nil},
		{"one failed poll is a blip", Input{Engines: []Engine{oMLX("down", 1)}}, "", nil},
		{"oMLX down", Input{Engines: []Engine{oMLX("down", 2)}}, KeyEngineDown, map[string]Severity{KeyEngineDown: Critical}},
		{"key rejected", Input{Engines: []Engine{oMLX("auth", 0)}}, KeyEngineAuth, map[string]Severity{KeyEngineAuth: Warning}},
		{"memory warning", Input{Host: mac(92, 10)}, KeyMemory, map[string]Severity{KeyMemory: Warning}},
		{"memory critical", Input{Host: mac(97, 10)}, KeyMemory, map[string]Severity{KeyMemory: Critical}},
		{"disk", Input{Host: mac(10, 96)}, KeyDisk, map[string]Severity{KeyDisk: Warning}},
		{"soft pressure", Input{Engines: []Engine{soft}}, KeyPressure, map[string]Severity{KeyPressure: Warning}},
		{"hard pressure", Input{Engines: []Engine{hard}}, KeyPressure, map[string]Severity{KeyPressure: Critical}},
		{"ok pressure", Input{Engines: []Engine{ok}}, "", nil},
		{"stall below threshold", Input{Engines: []Engine{stall2}}, "", nil},
		{"stall", Input{Engines: []Engine{stall3}}, KeyStall, map[string]Severity{KeyStall: Warning}},
		{"thermal", Input{Host: hot}, KeyThermal, map[string]Severity{KeyThermal: Critical}},
		{"unknown host raises nothing", Input{Host: unknownMac}, "", nil},
		{"no host raises nothing", Input{}, "", nil},
		{"several, in stable order", Input{Host: mac(96, 99), Engines: []Engine{worst}}, "engine-down,memory,disk", nil},
	}
	for _, c := range cases {
		c.in.Now = now
		got := Evaluate(c.in, Thresholds{})
		if keys(got) != c.want {
			t.Errorf("%s: alerts = %q, want %q", c.name, keys(got), c.want)
		}
		for _, a := range got.Alerts {
			if want, ok := c.sev[a.Key]; ok && a.Severity != want {
				t.Errorf("%s: %s severity %v, want %v", c.name, a.Key, a.Severity, want)
			}
		}
	}
}

func TestEvaluateTextMatchesWhatThePageShows(t *testing.T) {
	down := oMLX("down", 3)
	busy := Engine{Subject: EngineSubject(2), Name: "Studio", State: "running", Pressure: "hard",
		Waiting: 2, WaitStreak: 4, SupervisorProbed: true}
	auth := Engine{Subject: EngineSubject(3), Name: "Cloud", State: "auth", SupervisorProbed: true}
	twice := Engine{Subject: EngineSubject(4), Name: "Spare", State: "running", SupervisorProbed: true,
		Supervisor: &Supervisor{Conflict: true, Port: 8000, PortOwner: "python3", PortPID: 4242}}
	in := Input{Now: now, Host: &host.Reading{MemTotal: 100, MemUsed: 97, DiskTotal: 100, DiskUsed: 96, Thermal: "warning"},
		Engines: []Engine{down, busy, auth, twice}}
	texts := map[string]string{}
	for _, a := range Evaluate(in, Thresholds{}).Alerts {
		texts[a.Key] = a.Text
	}
	for k, want := range map[string]string{
		KeyEngineDown:  "oMLX is not answering",
		KeyEngineAuth:  "Cloud rejects its API key",
		KeyPressure:    "Studio: model memory pressure is hard",
		KeyStall:       "Studio: 2 request(s) queued and none completing",
		KeySupervisors: "Spare is run by two services (Homebrew and the launchd agent); they fight over the port",
		KeyForeignPort: "Port 8000 is held by python3 (pid 4242), which no service started",
		KeyMemory:      "System memory 97% used",
		KeyDisk:        "Disk 96% full",
		KeyThermal:     "macOS reports thermal throttling",
	} {
		if texts[k] != want {
			t.Errorf("%s text = %q, want %q", k, texts[k], want)
		}
	}
}

func TestThresholdsFromSettings(t *testing.T) {
	custom := Thresholds{MemWarnPct: 70, MemCritPct: 80, DiskWarnPct: 50, DownAfter: 4, StallAfter: 6}
	if got := Evaluate(Input{Now: now, Host: mac(75, 55)}, custom); keys(got) != "memory,disk" || got.Alerts[0].Severity != Warning {
		t.Errorf("custom limits should apply: %+v", got)
	}
	if got := Evaluate(Input{Now: now, Engines: []Engine{oMLX("down", 3)}}, custom); len(got.Alerts) != 0 {
		t.Errorf("down_after_polls=4 means 3 failures are not yet an alert: %+v", got)
	}
	e := oMLX("running", 0)
	e.Waiting, e.WaitStreak = 1, 5
	if got := Evaluate(Input{Now: now, Engines: []Engine{e}}, custom); len(got.Alerts) != 0 {
		t.Errorf("stall_after_polls=6: %+v", got)
	}
}

func TestResolveRepairsNonsense(t *testing.T) {
	if z := (Thresholds{}).Resolve(); z != Defaults() {
		t.Errorf("zero value should resolve to the defaults: %+v", z)
	}
	want := Thresholds{MemWarnPct: 90, MemCritPct: 95, DiskWarnPct: 95, DownAfter: 2, StallAfter: 3, EngineCritAfterHours: 0, QuotaWarnPct: 90}
	if Defaults() != want {
		t.Errorf("Defaults() = %+v, want %+v", Defaults(), want)
	}
	if r := (Thresholds{MemWarnPct: 90, MemCritPct: 60}).Resolve(); r.MemWarnPct != 90 || r.MemCritPct != 90 {
		t.Errorf("both written and contradicting: warn %v crit %v, want 90 90", r.MemWarnPct, r.MemCritPct)
	}
	// Only critical written, below the default warning: honour it and lower the warning.
	if r := (Thresholds{MemCritPct: 85}).Resolve(); r.MemCritPct != 85 || r.MemWarnPct > 85 {
		t.Errorf("explicit critical 85: warn %v crit %v", r.MemWarnPct, r.MemCritPct)
	}
	got := Evaluate(Input{Now: now, Host: mac(87, 10)}, Thresholds{MemCritPct: 85})
	if keys(got) != KeyMemory || got.Alerts[0].Severity != Critical {
		t.Errorf("87%% memory with critical 85 should be critical: %+v", got)
	}
	if neg := (Thresholds{MemWarnPct: -5, DownAfter: -1, EngineCritAfterHours: -3}).Resolve(); neg.MemWarnPct != 90 || neg.DownAfter != 2 || neg.EngineCritAfterHours != 0 {
		t.Errorf("negatives should fall back to defaults (hours to off): %+v", neg)
	}
	if q := (Thresholds{QuotaWarnPct: 250}).Resolve(); q.QuotaWarnPct != 100 {
		t.Errorf("quota warning 250%% resolved to %v, want 100", q.QuotaWarnPct)
	}
}

func TestStall(t *testing.T) {
	var s Stall
	steps := []struct {
		total         int64
		waiting, want int
	}{
		{10, 2, NoStreak}, // the first read has nothing to compare with
		{10, 2, 1},
		{10, 2, 2},
		{11, 2, 0}, // something completed: reset
		{11, 2, 1},
		{11, 0, 0}, // queue drained: reset
	}
	for i, st := range steps {
		if got := s.Observe(st.total, st.waiting); got != st.want {
			t.Errorf("step %d: streak = %d, want %d", i, got, st.want)
		}
	}
}

// An engine restart resets the completed-request counter to 0. The first poll
// after it is only a baseline, even when a queue is already waiting.
func TestStallFirstPollIsABaselineEvenAtZeroTotal(t *testing.T) {
	var s Stall
	if got := s.Observe(0, 3); got != NoStreak {
		t.Errorf("a first poll with total 0 and a queue should be a baseline, got streak %d", got)
	}
	if got := s.Observe(0, 3); got != 1 {
		t.Errorf("the second identical poll should start the streak, got %d", got)
	}
}

func TestOMLXDownIsCriticalOtherEnginesWarn(t *testing.T) {
	other := Engine{Subject: EngineSubject(2), Name: "mfluxible", State: "down", Fails: 2,
		DownSince: now.Add(-time.Minute), SupervisorProbed: true}
	got := Evaluate(Input{Now: now, Engines: []Engine{oMLX("down", 2), other}}, Thresholds{})
	if len(got.Alerts) != 2 {
		t.Fatalf("alerts = %+v, want two engine-down", got.Alerts)
	}
	if got.Alerts[0].Subject != "engine:1" || got.Alerts[0].Severity != Critical {
		t.Errorf("oMLX down = %+v, want critical", got.Alerts[0])
	}
	if got.Alerts[1].Subject != "engine:2" || got.Alerts[1].Severity != Warning || got.Alerts[1].Text != "mfluxible is not answering" {
		t.Errorf("other engine down = %+v, want a warning", got.Alerts[1])
	}
	other.Fails = 1
	if got := Evaluate(Input{Now: now, Engines: []Engine{other}}, Thresholds{}); len(got.Alerts) != 0 {
		t.Errorf("one failed read raised %+v", got.Alerts)
	}
}

func TestEngineTurnsCriticalAfterHours(t *testing.T) {
	e := Engine{Subject: EngineSubject(2), Name: "mfluxible", State: "down", Fails: 9, SupervisorProbed: true}
	sev := func(since time.Duration, hours float64) Severity {
		e.DownSince = now.Add(-since)
		r := Evaluate(Input{Now: now, Engines: []Engine{e}}, Thresholds{EngineCritAfterHours: hours})
		if len(r.Alerts) != 1 {
			t.Fatalf("alerts = %+v, want one", r.Alerts)
		}
		return r.Alerts[0].Severity
	}
	if s := sev(3*time.Hour, 2); s != Critical {
		t.Errorf("down 3h with a 2h limit = %v, want critical", s)
	}
	if s := sev(time.Hour, 2); s != Warning {
		t.Errorf("down 1h with a 2h limit = %v, want warning", s)
	}
	if s := sev(500*time.Hour, 0); s != Warning {
		t.Errorf("down 500h with the limit off = %v, want warning", s)
	}
}

func TestStoppedByAdminIsAWarningNotAnOutage(t *testing.T) {
	e := oMLX("down", 9)
	e.StoppedAt = time.Date(2027, 1, 15, 9, 30, 0, 0, time.Local)
	got := Evaluate(Input{Now: now, Engines: []Engine{e}}, Thresholds{})
	if len(got.Alerts) != 1 {
		t.Fatalf("alerts = %+v, want exactly one", got.Alerts)
	}
	a := got.Alerts[0]
	if a.Key != KeyEngineStopped || a.Severity != Warning || a.Text != "oMLX is stopped (by the admin, 09:30)" {
		t.Errorf("stopped engine alert = %+v", a)
	}
	// Running again: nothing, even though StoppedAt is still set.
	e.State = "running"
	if got := Evaluate(Input{Now: now, Engines: []Engine{e}}, Thresholds{}); len(got.Alerts) != 0 {
		t.Errorf("a running engine stopped earlier raised %+v", got.Alerts)
	}
}

func TestUnknownHostLeavesHostFamiliesUnknown(t *testing.T) {
	got := Evaluate(Input{Now: now}, Thresholds{})
	if len(got.Alerts) != 0 {
		t.Errorf("no host reading raised %+v", got.Alerts)
	}
	for _, k := range []string{KeyMemory, KeyDisk, KeyThermal} {
		if !got.IsUnknown(k, SubjectHost) {
			t.Errorf("no host reading: %s not unknown", k)
		}
	}
	got = Evaluate(Input{Now: now, Host: &host.Reading{MemUsed: -1, MemTotal: 100, DiskUsed: 50, DiskTotal: 100, Thermal: "nominal"}}, Thresholds{})
	if !got.IsUnknown(KeyMemory, SubjectHost) {
		t.Error("memory unread: memory should be unknown")
	}
	if got.IsUnknown(KeyDisk, SubjectHost) || got.IsUnknown(KeyThermal, SubjectHost) {
		t.Error("disk and thermal were read: they are known")
	}
	got = Evaluate(Input{Now: now, Host: &host.Reading{MemUsed: 10, MemTotal: 100, DiskUsed: 50, DiskTotal: 100}}, Thresholds{})
	if !got.IsUnknown(KeyThermal, SubjectHost) || got.IsUnknown(KeyMemory, SubjectHost) {
		t.Error("thermal \"\" is unknown, memory read is known")
	}
}

func TestUnknownEngineStateLeavesEngineFamiliesUnknown(t *testing.T) {
	e := oMLX("", 0)
	e.StoppedAt = now.Add(-time.Hour)
	got := Evaluate(Input{Now: now, Engines: []Engine{e}}, Thresholds{})
	if len(got.Alerts) != 0 {
		t.Errorf("an unread engine raised %+v", got.Alerts)
	}
	for _, k := range []string{KeyEngineStopped, KeyEngineDown, KeyEngineAuth, KeyPressure, KeyStall} {
		if !got.IsUnknown(k, "engine:1") {
			t.Errorf("%s should be unknown for engine:1", k)
		}
	}
	if got.IsUnknown(KeyEngineDown, "engine:2") {
		t.Error("another engine's families are not unknown")
	}
	// Running, but the engine gave no pressure or queue figure: those two stay unknown.
	r := oMLX("running", 0)
	r.Waiting = -1
	got = Evaluate(Input{Now: now, Engines: []Engine{r}}, Thresholds{})
	if !got.IsUnknown(KeyPressure, "engine:1") || !got.IsUnknown(KeyStall, "engine:1") {
		t.Error("running without pressure or queue figures: pressure and stall should be unknown")
	}
	if got.IsUnknown(KeyEngineDown, "engine:1") {
		t.Error("running is a known state: engine-down is known")
	}
	// Down is a known state: pressure and stall are known (and clear).
	got = Evaluate(Input{Now: now, Engines: []Engine{oMLX("down", 1)}}, Thresholds{})
	if got.IsUnknown(KeyPressure, "engine:1") || got.IsUnknown(KeyStall, "engine:1") {
		t.Error("a down engine's pressure and stall are known")
	}
}

func TestSupervisorFamiliesUnknownWhenNotProbed(t *testing.T) {
	e := oMLX("running", 0)
	e.SupervisorProbed = false
	e.Supervisor = &Supervisor{Conflict: true}
	got := Evaluate(Input{Now: now, Engines: []Engine{e}}, Thresholds{})
	if len(got.Alerts) != 0 {
		t.Errorf("an unprobed supervisor raised %+v", got.Alerts)
	}
	if !got.IsUnknown(KeySupervisors, "engine:1") || !got.IsUnknown(KeyForeignPort, "engine:1") {
		t.Error("supervisors and foreign-port should be unknown when not probed")
	}
	e.SupervisorProbed = true
	got = Evaluate(Input{Now: now, Engines: []Engine{e}}, Thresholds{})
	if keys(got) != KeySupervisors || got.IsUnknown(KeySupervisors, "engine:1") {
		t.Errorf("probed conflict: alerts %q", keys(got))
	}
}

func TestQuotaAlerts(t *testing.T) {
	in := Input{Now: now, QuotasRead: true, Quotas: []Quota{
		{Client: "alice", Limit: 100, Used: 90},
		{Client: "bob", Limit: 100, Used: 100},
		{Client: "carol", Limit: 0, Used: 5000},
		{Client: "dave", Limit: 100, Used: 89},
	}}
	got := Evaluate(in, Thresholds{})
	if len(got.Alerts) != 2 {
		t.Fatalf("alerts = %+v, want alice and bob", got.Alerts)
	}
	if a := got.Alerts[0]; a.Subject != "client:alice" || a.Severity != Warning || a.Text != "alice has used 90% of its daily token quota" {
		t.Errorf("alice = %+v", a)
	}
	if b := got.Alerts[1]; b.Subject != "client:bob" || b.Severity != Warning || b.Text != "bob has used its daily token quota and is refused until 00:00 UTC" {
		t.Errorf("bob = %+v", b)
	}
	in.QuotasRead = false
	got = Evaluate(in, Thresholds{})
	if len(got.Alerts) != 0 || !got.IsUnknown(KeyQuota, "client:x") {
		t.Errorf("quotas not read: alerts %+v, unknown %v", got.Alerts, got.IsUnknown(KeyQuota, "client:x"))
	}
	if got.IsUnknown(KeyMemory, "client:x") {
		t.Error("the quota wildcard must not cover other keys")
	}
}

func TestSeverityRoundTrips(t *testing.T) {
	for _, s := range []Severity{Info, Warning, Critical} {
		if ParseSeverity(s.String()) != s {
			t.Errorf("ParseSeverity(%q) = %v", s.String(), ParseSeverity(s.String()))
		}
	}
	if Critical.String() != "critical" || Warning.String() != "warning" || Info.String() != "info" {
		t.Error("severity names are what the store keeps")
	}
}

// Too few reads to raise an alert are also too few to clear one that is open:
// after a restart of gateway42 the counts begin again at one.
func TestTooFewReadsDecideNothing(t *testing.T) {
	th := Thresholds{DownAfter: 3, StallAfter: 3}
	downs := []struct {
		state   string
		fails   int
		unknown bool
	}{{"down", 1, true}, {"down", 2, true}, {"down", 3, false}, {"running", 0, false}}
	for _, c := range downs {
		got := Evaluate(Input{Now: now, Engines: []Engine{oMLX(c.state, c.fails)}}, th)
		if got.IsUnknown(KeyEngineDown, "engine:1") != c.unknown {
			t.Errorf("%s after %d failed reads of 3: engine-down unknown = %v, want %v", c.state, c.fails, !c.unknown, c.unknown)
		}
	}
	stalls := []struct {
		waiting, streak int
		unknown         bool
	}{{2, NoStreak, true}, {2, 1, true}, {2, 2, true}, {2, 3, false}, {2, 0, false}, {0, NoStreak, false}, {0, 0, false}}
	for _, c := range stalls {
		e := oMLX("running", 0)
		e.Waiting, e.WaitStreak = c.waiting, c.streak
		got := Evaluate(Input{Now: now, Engines: []Engine{e}}, th)
		if got.IsUnknown(KeyStall, "engine:1") != c.unknown {
			t.Errorf("%d waiting, streak %d of 3: stall unknown = %v, want %v", c.waiting, c.streak, !c.unknown, c.unknown)
		}
	}
}

// An open memory or disk alert ends two points below its limit, so a reading
// that hovers there is one alert and not a hundred.
func TestAlertEndsBelowItsLimit(t *testing.T) {
	open := map[Family]bool{{KeyMemory, SubjectHost}: true, {KeyDisk, SubjectHost}: true}
	for _, c := range []struct {
		mem, disk int64
		open      map[Family]bool
		want      string
	}{
		{89, 94, nil, ""},
		{90, 95, nil, "memory,disk"},
		{89, 94, open, "memory,disk"},
		{88, 93, open, "memory,disk"},
		{87, 92, open, ""},
	} {
		got := Evaluate(Input{Now: now, Host: mac(c.mem, c.disk), Open: c.open}, Thresholds{})
		if keys(got) != c.want {
			t.Errorf("memory %d%%, disk %d%%, open %v: alerts %q, want %q", c.mem, c.disk, c.open != nil, keys(got), c.want)
		}
	}
	got := Evaluate(Input{Now: now, Host: mac(89, 50), Open: open}, Thresholds{})
	if len(got.Alerts) != 1 || got.Alerts[0].Severity != Warning || got.Alerts[0].Text != "System memory 89% used" {
		t.Errorf("just under the limit = %+v, want a warning with the current figure", got.Alerts)
	}
}

func TestImageEngineDownIsAWarning(t *testing.T) {
	img := Engine{Subject: EngineSubject(2), Name: "mfluxible", State: "down", Fails: 2,
		DownSince: now.Add(-3 * time.Hour), SupervisorProbed: true}
	chat := img
	chat.Subject, chat.Name, chat.CriticalWhenDown = EngineSubject(1), "oMLX", true
	got := Evaluate(Input{Now: now, Engines: []Engine{chat, img}}, Thresholds{})
	if len(got.Alerts) != 2 || got.Alerts[0].Severity != Critical || got.Alerts[1].Severity != Warning {
		t.Fatalf("alerts = %+v, want the chat engine critical and the image engine a warning", got.Alerts)
	}
	got = Evaluate(Input{Now: now, Engines: []Engine{img}}, Thresholds{EngineCritAfterHours: 2})
	if len(got.Alerts) != 1 || got.Alerts[0].Severity != Critical {
		t.Errorf("down 3h past a 2h limit = %+v, want critical", got.Alerts)
	}
}

func TestTwoAgentsConflictNamesThem(t *testing.T) {
	e := Engine{Subject: EngineSubject(3), Name: "mfluxible", State: "running", SupervisorProbed: true,
		Supervisor: &Supervisor{Conflict: true, Which: "nl.org42.mfluxible and com.mfluxible.serve", Port: 8420}}
	for _, a := range Evaluate(Input{Now: now, Engines: []Engine{e}}, Thresholds{}).Alerts {
		if a.Key == KeySupervisors {
			if want := "mfluxible is run by two services (nl.org42.mfluxible and com.mfluxible.serve); they fight over the port"; a.Text != want {
				t.Errorf("text %q, want %q", a.Text, want)
			}
			return
		}
	}
	t.Error("no supervisor alert")
}

func TestStartingIsNotAnOutage(t *testing.T) {
	since := now.Add(-10 * time.Minute)
	alerts := func(e Engine) (texts, sevs map[string]string) {
		texts, sevs = map[string]string{}, map[string]string{}
		for _, a := range Evaluate(Input{Now: now, Engines: []Engine{e}}, Thresholds{}).Alerts {
			texts[a.Key], sevs[a.Key] = a.Text, a.Severity.String()
		}
		return texts, sevs
	}
	e := Engine{Subject: EngineSubject(3), Name: "mfluxible", State: "down", Fails: 9, DownSince: since,
		StartingSince: since, StartingUntil: now.Add(20 * time.Minute), SupervisorProbed: true}
	texts, sevs := alerts(e)
	if want := "mfluxible is starting (since " + since.Local().Format("15:04") + ")"; texts[KeyEngineStarting] != want || sevs[KeyEngineStarting] != "warning" {
		t.Errorf("starting = %q (%s), want %q as a warning", texts[KeyEngineStarting], sevs[KeyEngineStarting], want)
	}
	if _, ok := texts[KeyEngineDown]; ok {
		t.Error("a starting engine is called not answering")
	}

	stopped := e
	stopped.StoppedAt = now.Add(-time.Hour) // a restart: stopped, then starting
	if texts, _ := alerts(stopped); texts[KeyEngineStarting] == "" || texts[KeyEngineStopped] != "" {
		t.Errorf("a restart that is starting = %v", texts)
	}

	late := e
	late.StartingUntil = now.Add(-time.Second)
	if texts, _ := alerts(late); texts[KeyEngineStarting] != "" || texts[KeyEngineDown] == "" {
		t.Errorf("past its wait = %v, want not answering", texts)
	}

	up := e
	up.State, up.Fails = "running", 0
	if texts, _ := alerts(up); texts[KeyEngineStarting] != "" || texts[KeyEngineDown] != "" {
		t.Errorf("running = %v, want neither", texts)
	}
}
