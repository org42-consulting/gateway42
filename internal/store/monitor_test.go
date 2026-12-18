package store

import (
	"slices"
	"testing"
	"time"
)

// monBase is a fixed instant on a 30-minute boundary, so the 5-minute and
// 30-minute buckets the tests use start exactly here.
var monBase = time.Unix(1_800_000_000, 0)

func TestSaveTickStoresUnknownAsNull(t *testing.T) {
	withTestDB(t)
	h := &HostSample{At: monBase, CPUPct: 12, GPUPct: -1, MemUsed: -1, MemTotal: 100,
		DiskUsed: 50, DiskTotal: 100, Thermal: ""}
	es := []EngineSample{{At: monBase, EngineID: 2, State: "", Active: -1, Waiting: -1,
		TotalRequests: -1, MemUsed: -1, MemCeiling: -1}}
	if err := st.SaveTick(h, es, AlertDiff{}); err != nil {
		t.Fatalf("SaveTick: %v", err)
	}

	var gpuNull, memNull, thermalNull, cpuNull bool
	if err := dbRead.QueryRow(`SELECT gpu_pct IS NULL, mem_used IS NULL, thermal IS NULL, cpu_pct IS NULL
		FROM host_samples`).Scan(&gpuNull, &memNull, &thermalNull, &cpuNull); err != nil {
		t.Fatalf("select host_samples: %v", err)
	}
	if !gpuNull || !memNull || !thermalNull || cpuNull {
		t.Errorf("NULLs: gpu %v mem %v thermal %v cpu %v; want true true true false", gpuNull, memNull, thermalNull, cpuNull)
	}
	var stateNull, activeNull bool
	if err := dbRead.QueryRow(`SELECT state IS NULL, active IS NULL FROM engine_samples`).Scan(&stateNull, &activeNull); err != nil {
		t.Fatalf("select engine_samples: %v", err)
	}
	if !stateNull || !activeNull {
		t.Errorf("engine NULLs: state %v active %v; want true true", stateNull, activeNull)
	}

	pts, err := st.HostSeries(monBase.Add(-time.Minute), 5*time.Minute)
	if err != nil {
		t.Fatalf("HostSeries: %v", err)
	}
	if len(pts) != 1 {
		t.Fatalf("points = %d, want 1", len(pts))
	}
	p := pts[0]
	if p.CPUPct != 12 || p.GPUPct != -1 || p.MemPct != -1 || p.DiskPct != 50 {
		t.Errorf("point = %+v, want CPU 12, GPU -1, Mem -1, Disk 50", p)
	}
}

func TestSaveTickAppliesAlertDiffInOneTransaction(t *testing.T) {
	withTestDB(t)
	opened := AlertDiff{Opened: []AlertEvent{
		{Key: "memory", Subject: "host", Severity: "warning", Peak: "warning", Text: "System memory 91% used", StartedAt: monBase},
		{Key: "engine-down", Subject: "engine:1", Severity: "critical", Peak: "critical", Text: "oMLX is not answering", StartedAt: monBase},
	}}
	if err := st.SaveTick(nil, nil, opened); err != nil {
		t.Fatalf("SaveTick open: %v", err)
	}
	open, err := st.OpenAlertEvents()
	if err != nil || len(open) != 2 {
		t.Fatalf("OpenAlertEvents = %v, %v; want 2 events", open, err)
	}
	var mem, down AlertEvent
	for _, e := range open {
		switch e.Key {
		case "memory":
			mem = e
		case "engine-down":
			down = e
		}
	}
	if mem.ID == 0 || down.ID == 0 || !mem.StartedAt.Equal(monBase) || mem.Ended != "" || !mem.ClearedAt.IsZero() {
		t.Fatalf("opened events read back wrong: %+v %+v", mem, down)
	}

	later := monBase.Add(time.Minute)
	change := AlertDiff{
		Updated: []AlertEvent{{ID: mem.ID, Severity: "critical", Peak: "critical", Text: "System memory 96% used"}},
		Closed:  []AlertEvent{{ID: down.ID, ClearedAt: later, Ended: EndedCleared}},
	}
	if err := st.SaveTick(nil, nil, change); err != nil {
		t.Fatalf("SaveTick change: %v", err)
	}
	open, err = st.OpenAlertEvents()
	if err != nil || len(open) != 1 {
		t.Fatalf("OpenAlertEvents after change = %v, %v; want 1", open, err)
	}
	if open[0].ID != mem.ID || open[0].Severity != "critical" || open[0].Peak != "critical" || open[0].Text != "System memory 96% used" {
		t.Errorf("updated event = %+v", open[0])
	}

	// A diff that closes an event that does not exist fails the whole tick:
	// the host sample written before it is rolled back.
	bad := AlertDiff{Closed: []AlertEvent{{ID: 9999, ClearedAt: later, Ended: EndedCleared}}}
	if err := st.SaveTick(&HostSample{At: later, CPUPct: 5}, nil, bad); err == nil {
		t.Fatal("SaveTick closing an unknown event: no error")
	}
	var n int
	if err := dbRead.QueryRow(`SELECT COUNT(*) FROM host_samples`).Scan(&n); err != nil || n != 0 {
		t.Errorf("host_samples after failed tick = %d, %v; want 0", n, err)
	}
	// Closing an event that is already closed is an error too.
	again := AlertDiff{Closed: []AlertEvent{{ID: down.ID, ClearedAt: later, Ended: EndedCleared}}}
	if err := st.SaveTick(nil, nil, again); err == nil {
		t.Error("SaveTick closing a closed event: no error")
	}
}

func TestSaveTickOpensAnEventAlreadyClosed(t *testing.T) {
	withTestDB(t)
	gap := AlertEvent{Key: "gap", Subject: "gateway42", Severity: "info", Peak: "info",
		Text: "gateway42 was not running", StartedAt: monBase, ClearedAt: monBase.Add(4 * time.Minute), Ended: EndedCleared}
	if err := st.SaveTick(nil, nil, AlertDiff{Opened: []AlertEvent{gap}}); err != nil {
		t.Fatalf("SaveTick: %v", err)
	}
	if open, _ := st.OpenAlertEvents(); len(open) != 0 {
		t.Errorf("open events = %v, want none", open)
	}
	got, err := st.AlertEvents(AlertQuery{From: monBase.Add(-time.Hour)})
	if err != nil || len(got) != 1 {
		t.Fatalf("AlertEvents = %v, %v", got, err)
	}
	if !got[0].ClearedAt.Equal(monBase.Add(4*time.Minute)) || got[0].Ended != EndedCleared {
		t.Errorf("gap read back as %+v", got[0])
	}
}

func TestAlertEventsSinceIncludesStartedOrClearedAfterFrom(t *testing.T) {
	withTestDB(t)
	from := monBase
	ev := func(key, subject, sev, peak string, started time.Time, cleared time.Time) AlertEvent {
		e := AlertEvent{Key: key, Subject: subject, Severity: sev, Peak: peak, Text: key, StartedAt: started, ClearedAt: cleared}
		if !cleared.IsZero() {
			e.Ended = EndedCleared
		}
		return e
	}
	var none time.Time
	d := AlertDiff{Opened: []AlertEvent{
		ev("A", "host", "warning", "critical", from.Add(-2*time.Hour), from.Add(time.Hour)), // cleared after From
		ev("B", "host", "warning", "warning", from.Add(-3*time.Hour), from.Add(-time.Hour)), // all before From
		ev("C", "engine:1", "warning", "warning", from.Add(30*time.Minute), none),           // started after From
		ev("D", "engine:1", "warning", "warning", from.Add(-5*time.Hour), none),             // open, started before From
		ev("E", "host", "warning", "warning", from.Add(3*time.Hour), none),                  // after To
	}}
	if err := st.SaveTick(nil, nil, d); err != nil {
		t.Fatalf("SaveTick: %v", err)
	}
	keys := func(q AlertQuery) []string {
		t.Helper()
		got, err := st.AlertEvents(q)
		if err != nil {
			t.Fatalf("AlertEvents(%+v): %v", q, err)
		}
		var out []string
		for _, e := range got {
			out = append(out, e.Key)
		}
		return out
	}
	to := from.Add(2 * time.Hour)
	cases := []struct {
		name string
		q    AlertQuery
		want []string
	}{
		{"window, newest first", AlertQuery{From: from, To: to}, []string{"C", "A"}},
		{"no upper bound", AlertQuery{From: from}, []string{"E", "C", "A"}},
		{"subject", AlertQuery{From: from, To: to, Subject: "host"}, []string{"A"}},
		{"severity matches the peak", AlertQuery{From: from, To: to, Severity: "critical"}, []string{"A"}},
		{"limit", AlertQuery{From: from, To: to, Limit: 1}, []string{"C"}},
	}
	for _, c := range cases {
		got := keys(c.q)
		if len(got) != len(c.want) {
			t.Errorf("%s: keys = %v, want %v", c.name, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: keys = %v, want %v", c.name, got, c.want)
				break
			}
		}
	}
}

func TestHostSeriesBucketsAverages(t *testing.T) {
	withTestDB(t)
	for i, cpu := range []float64{10, 20, 30, 40} {
		h := &HostSample{At: monBase.Add(time.Duration(i) * time.Minute), CPUPct: cpu, GPUPct: 4,
			MemUsed: 50, MemTotal: 200, DiskUsed: 1, DiskTotal: 4, Thermal: "nominal"}
		if err := st.SaveTick(h, nil, AlertDiff{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SaveTick(&HostSample{At: monBase.Add(5 * time.Minute), CPUPct: 90, GPUPct: -1,
		MemUsed: -1, MemTotal: -1, DiskUsed: -1, DiskTotal: -1}, nil, AlertDiff{}); err != nil {
		t.Fatal(err)
	}
	// A sample before since is left out.
	if err := st.SaveTick(&HostSample{At: monBase.Add(-time.Hour), CPUPct: 99}, nil, AlertDiff{}); err != nil {
		t.Fatal(err)
	}
	pts, err := st.HostSeries(monBase, 5*time.Minute)
	if err != nil {
		t.Fatalf("HostSeries: %v", err)
	}
	if len(pts) != 2 {
		t.Fatalf("points = %+v, want 2", pts)
	}
	if !pts[0].At.Equal(monBase) || pts[0].CPUPct != 25 || pts[0].GPUPct != 4 || pts[0].MemPct != 25 || pts[0].DiskPct != 25 {
		t.Errorf("first point = %+v, want At base, CPU 25, GPU 4, Mem 25, Disk 25", pts[0])
	}
	if !pts[1].At.Equal(monBase.Add(5*time.Minute)) || pts[1].CPUPct != 90 || pts[1].MemPct != -1 || pts[1].DiskPct != -1 {
		t.Errorf("second point = %+v", pts[1])
	}
}

func TestEngineSeriesUpShare(t *testing.T) {
	withTestDB(t)
	var es []EngineSample
	for i, state := range []string{"running", "running", "down", "running"} {
		es = append(es, EngineSample{At: monBase.Add(time.Duration(i) * time.Minute), EngineID: 3, State: state,
			Active: i, Waiting: 0, MemUsed: 4 << 30, MemCeiling: 8 << 30})
	}
	// Another engine's rows and an unknown reading do not count.
	es = append(es,
		EngineSample{At: monBase, EngineID: 4, State: "down", Active: 9, MemUsed: 1, MemCeiling: 1},
		EngineSample{At: monBase.Add(4 * time.Minute), EngineID: 3, State: "", Active: -1, MemUsed: -1, MemCeiling: -1})
	if err := st.SaveTick(nil, es, AlertDiff{}); err != nil {
		t.Fatal(err)
	}
	pts, err := st.EngineSeries(3, monBase, 5*time.Minute)
	if err != nil {
		t.Fatalf("EngineSeries: %v", err)
	}
	if len(pts) != 1 {
		t.Fatalf("points = %+v, want 1", pts)
	}
	p := pts[0]
	if p.UpShare != 0.75 || p.Active != 1.5 || p.MemUsed != 4<<30 || p.MemCeiling != 8<<30 {
		t.Errorf("point = %+v, want UpShare 0.75, Active 1.5, MemUsed 4 GiB, MemCeiling 8 GiB", p)
	}
}

func insertRequestLog(t *testing.T, at time.Time, path, engine string, status, streamed, ttft, dur, in, out int) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO request_logs(ts, method, path, client_ip, status_code, engine_name,
		streamed, ttft_ms, duration_ms, in_tokens, out_tokens) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		at.UTC().Format(time.RFC3339), "POST", path, "10.0.0.1", status, engine, streamed, ttft, dur, in, out); err != nil {
		t.Fatalf("insert request_logs: %v", err)
	}
}

func TestSpeedSeriesFromRequestLog(t *testing.T) {
	withTestDB(t)
	chat := "/v1/chat/completions"
	insertRequestLog(t, monBase.Add(time.Minute), chat, "oMLX", 200, 1, 200, 2200, 10, 100) // 50 tok/s
	insertRequestLog(t, monBase.Add(2*time.Minute), chat, "oMLX", 200, 1, 0, 2200, 10, 100) // no ttft
	insertRequestLog(t, monBase.Add(2*time.Minute), chat, "oMLX", 200, 1, 200, 2200, 10, 0) // no output
	insertRequestLog(t, monBase.Add(2*time.Minute), chat, "other", 200, 1, 200, 1200, 10, 100)
	insertRequestLog(t, monBase.Add(2*time.Minute), chat, "oMLX", 200, 0, 200, 2200, 10, 100) // not streamed
	insertRequestLog(t, monBase.Add(-time.Hour), chat, "oMLX", 200, 1, 100, 1100, 10, 100)    // before since

	pts, err := st.SpeedSeries("oMLX", monBase, 5*time.Minute)
	if err != nil {
		t.Fatalf("SpeedSeries: %v", err)
	}
	if len(pts) != 1 || !pts[0].At.Equal(monBase) || pts[0].OutTPS != 50 || pts[0].Requests != 1 {
		t.Errorf("points = %+v, want one at base with 50 tok/s from 1 request", pts)
	}
}

func TestModelsAnswered(t *testing.T) {
	withTestDB(t)
	if got, err := st.ModelsAnswered("oMLX", monBase); err != nil || got == nil || len(got) != 0 {
		t.Errorf("an empty log: %v, %v, want an empty list", got, err)
	}
	insert := func(at time.Time, engine string, status int, requested, served string) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO request_logs(ts, method, path, client_ip, status_code, engine_name, model_requested, model_served)
			VALUES (?, 'POST', '/v1/chat/completions', '10.0.0.1', ?, ?, ?, ?)`, at.UTC().Format(time.RFC3339), status, engine, requested, served); err != nil {
			t.Fatal(err)
		}
	}
	insert(monBase.Add(time.Minute), "oMLX", 200, "chat", "qwen")
	insert(monBase.Add(2*time.Minute), "oMLX", 200, "chat", "qwen")
	insert(monBase.Add(time.Minute), "oMLX", 200, "embed", "")
	insert(monBase.Add(time.Minute), "oMLX", 500, "broken", "")
	insert(monBase.Add(time.Minute), "other", 200, "elsewhere", "")
	insert(monBase.Add(-time.Minute), "oMLX", 200, "earlier", "")
	got, err := st.ModelsAnswered("oMLX", monBase)
	slices.Sort(got)
	if want := []string{"chat", "embed", "qwen"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("models = %v, %v, want %v", got, err, want)
	}
}

func TestCountsSince(t *testing.T) {
	withTestDB(t)
	got, err := st.CountsSince(monBase)
	if err != nil || got != (DayCounts{}) {
		t.Fatalf("empty CountsSince = %+v, %v; want zero", got, err)
	}

	img := "/v1/images/generations"
	insertRequestLog(t, monBase.Add(-time.Hour), img, "mfluxible", 200, 0, 0, 9000, 0, 0) // before since
	got, err = st.CountsSince(monBase)
	if err != nil || got.Renders != 0 || !got.RendersEver {
		t.Fatalf("CountsSince after an old render = %+v, %v; want Renders 0, RendersEver true", got, err)
	}

	insertRequestLog(t, monBase.Add(-time.Minute), "/v1/chat/completions", "oMLX", 200, 1, 10, 100, 10, 10)
	insertRequestLog(t, monBase.Add(time.Minute), "/v1/chat/completions", "oMLX", 200, 1, 10, 100, 100, 50)
	insertRequestLog(t, monBase.Add(2*time.Minute), img, "mfluxible", 200, 0, 0, 9000, 0, 0)
	insertRequestLog(t, monBase.Add(3*time.Minute), img, "mfluxible", 500, 0, 0, 9000, 0, 0)
	got, err = st.CountsSince(monBase)
	want := DayCounts{Requests: 3, Tokens: 150, Renders: 1, RendersEver: true}
	if err != nil || got != want {
		t.Errorf("CountsSince = %+v, %v; want %+v", got, err, want)
	}
}

func TestPruneMonitor(t *testing.T) {
	withTestDB(t)
	now := monBase
	day := 24 * time.Hour
	if err := st.SaveTick(&HostSample{At: now.Add(-8 * day), CPUPct: 1}, []EngineSample{{At: now.Add(-8 * day), EngineID: 1, State: "running"}}, AlertDiff{}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveTick(&HostSample{At: now.Add(-6 * day), CPUPct: 1}, []EngineSample{{At: now.Add(-6 * day), EngineID: 1, State: "running"}}, AlertDiff{}); err != nil {
		t.Fatal(err)
	}
	d := AlertDiff{Opened: []AlertEvent{
		{Key: "old", Subject: "host", Severity: "warning", Peak: "warning", Text: "old", StartedAt: now.Add(-92 * day), ClearedAt: now.Add(-91 * day), Ended: EndedCleared},
		{Key: "recent", Subject: "host", Severity: "warning", Peak: "warning", Text: "recent", StartedAt: now.Add(-90 * day), ClearedAt: now.Add(-89 * day), Ended: EndedCleared},
		{Key: "open", Subject: "host", Severity: "warning", Peak: "warning", Text: "open", StartedAt: now.Add(-100 * day)},
	}}
	if err := st.SaveTick(nil, nil, d); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneMonitor(now, 7, 90)
	if err != nil || n != 3 {
		t.Fatalf("PruneMonitor = %d, %v; want 3 rows", n, err)
	}
	var hosts, engines, events int
	_ = dbRead.QueryRow(`SELECT COUNT(*) FROM host_samples`).Scan(&hosts)
	_ = dbRead.QueryRow(`SELECT COUNT(*) FROM engine_samples`).Scan(&engines)
	_ = dbRead.QueryRow(`SELECT COUNT(*) FROM alert_events`).Scan(&events)
	if hosts != 1 || engines != 1 || events != 2 {
		t.Errorf("left: hosts %d engines %d events %d; want 1 1 2", hosts, engines, events)
	}
	if last, ok, err := st.LastSampleAt(); err != nil || !ok || !last.Equal(now.Add(-6*day)) {
		t.Errorf("LastSampleAt = %v, %v, %v; want the 6-day-old sample", last, ok, err)
	}
}

func TestLastSampleAtEmpty(t *testing.T) {
	withTestDB(t)
	if _, ok, err := st.LastSampleAt(); err != nil || ok {
		t.Errorf("LastSampleAt on an empty store = ok %v, err %v; want false, nil", ok, err)
	}
}

// speedLog writes n streamed requests of model at tps tokens a second.
func speedLog(t *testing.T, at time.Time, model string, n int, tps int) {
	t.Helper()
	for range n {
		insertRequestLog(t, at, "/v1/chat/completions", "oMLX", 200, 1, 100, 1100, 10, tps)
	}
	if _, err := db.Exec(`UPDATE request_logs SET model_served = ? WHERE model_served = ''`, model); err != nil {
		t.Fatal(err)
	}
}

// Switching to a larger model is not a slowdown: each is measured against
// itself.
func TestModelSpeedsAreComparedPerModel(t *testing.T) {
	withTestDB(t)
	now := monBase
	speedLog(t, now.Add(-20*time.Hour), "small", 3, 80)
	speedLog(t, now.Add(-5*time.Minute), "large", 3, 20)
	got, err := st.ModelSpeeds("oMLX", now)
	if err != nil || len(got) != 0 {
		t.Errorf("speeds = %+v, %v; want none, neither model has both", got, err)
	}

	speedLog(t, now.Add(-10*time.Minute), "small", 3, 30)
	speedLog(t, now.Add(-3*time.Hour), "small", 3, 50) // its best hour is the older one
	speedLog(t, now.Add(-30*time.Hour), "small", 3, 200)
	got, err = st.ModelSpeeds("oMLX", now)
	if err != nil || len(got) != 1 || got[0] != (ModelSpeed{Model: "small", Now: 30, Best: 80}) {
		t.Errorf("speeds = %+v, %v; want small at 30, best 80", got, err)
	}
	if got, _ := st.ModelSpeeds("other", now); len(got) != 0 {
		t.Errorf("another engine's speeds = %+v", got)
	}
}

func TestModelSpeedsNeedThreeRequests(t *testing.T) {
	withTestDB(t)
	now := monBase
	speedLog(t, now.Add(-10*time.Hour), "a", 3, 80)
	speedLog(t, now.Add(-5*time.Minute), "a", 2, 10)
	speedLog(t, now.Add(-10*time.Hour), "b", 2, 80)
	speedLog(t, now.Add(-5*time.Minute), "b", 3, 10)
	if got, err := st.ModelSpeeds("oMLX", now); err != nil || len(got) != 0 {
		t.Errorf("speeds = %+v, %v; want none", got, err)
	}
}

func TestAddTimelineNote(t *testing.T) {
	withTestDB(t)
	if err := st.AddTimelineNote("engine_recognised", "engine:3", "a note", monBase); err != nil {
		t.Fatalf("AddTimelineNote: %v", err)
	}
	if open, _ := st.OpenAlertEvents(); len(open) != 0 {
		t.Errorf("open events = %v, want none", open)
	}
	got, err := st.AlertEvents(AlertQuery{From: monBase.Add(-time.Minute)})
	if err != nil || len(got) != 1 {
		t.Fatalf("AlertEvents = %v, %v", got, err)
	}
	e := got[0]
	if e.Key != "engine_recognised" || e.Subject != "engine:3" || e.Severity != "info" || e.Peak != "info" ||
		e.Text != "a note" || !e.StartedAt.Equal(monBase) || !e.ClearedAt.Equal(monBase) || e.Ended != EndedCleared {
		t.Errorf("note = %+v", e)
	}
}
