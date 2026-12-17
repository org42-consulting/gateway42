package web

import (
	"context"
	"fmt"
	"gateway42/internal/diagnose"
	"gateway42/internal/engine"
	"gateway42/internal/host"
	"gateway42/internal/monitor"
	"gateway42/internal/omlx"
	"strings"
	"testing"
	"time"
)

// slowAnswers is an oMLX with these requests and pressure level.
func slowAnswers(active, waiting int, level string) map[string]string {
	return map[string]string{
		"/health":           `{}`,
		"/v1/models":        `{"data":[]}`,
		"/api/status":       fmt.Sprintf(`{"version":"0.8.6","active_requests":%d,"waiting_requests":%d,"cache_efficiency":90,"total_requests":100}`, active, waiting),
		"/v1/models/status": `{"final_ceiling":54000000000,"models":[]}`,
		"/admin/api/activity": `{"active_models":{"models":[],"model_memory_used":49000000000,
			"memory_pressure":{"enabled":true,"soft_bytes":40000000000,"hard_bytes":48000000000,"pressure_level":"` + level + `"}}}`,
	}
}

// withHostReading gives ws a monitor whose last tick read h.
func withHostReading(t *testing.T, ws *Server, h host.Reading) {
	t.Helper()
	ws.monitor = monitor.New(monitor.Options{Store: st, Interval: 15 * time.Second, Sources: monitor.Sources{
		Engines:  func() []engine.Config { return nil },
		ReadHost: func(context.Context) host.Reading { h.At = time.Now(); return h },
	}})
	ws.monitor.Tick(t.Context())
}

func slowCard(t *testing.T, body string) string {
	t.Helper()
	if !strings.Contains(body, `id="ov-slow-h"`) {
		return ""
	}
	return plain(between(body, `id="ov-slow-h"`, "</section>"))
}

func TestOverviewSaysWhyItIsSlow(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withLiveEngines(t, omlxAnswers(t, slowAnswers(1, 0, "hard")))
	for _, path := range []string{"/admin/engines/1/overview", "/admin/engines?engine=1"} { // the refresh, and the page itself
		got := slowCard(t, serveEngines(t, adminGet(t, path)).Body.String())
		for _, want := range []string{"Fix this first: Model memory is at its hard limit.", "49.0 GB in use; the soft limit is 40.0 GB.", "Unload a model you are not using on the Models tab."} {
			if !strings.Contains(got, want) {
				t.Errorf("%s: card lacks %q: %s", path, want, got)
			}
		}
	}

	withLiveEngines(t, omlxAnswers(t, slowAnswers(0, 0, "ok")))
	if got := slowCard(t, serveEngines(t, adminGet(t, "/admin/engines/1/overview")).Body.String()); !strings.Contains(got, "Nothing in the readings explains slowness.") {
		t.Errorf("card = %s", got)
	}
}

// What this Mac is doing explains only an engine that runs on it.
func TestSlowCardReadsTheMacOfALocalEngineOnly(t *testing.T) {
	withTestDB(t)
	o := omlx.Overview{EngineID: 1, EngineName: "studio", Kind: omlx.KindOMLX, State: omlx.StateRunning, RatesKnown: true, Active: 1}
	for url, want := range map[string]string{"http://127.0.0.1:8000": "memory cpu", "http://10.0.0.5:8000": ""} {
		useEngines(t, []engine.Config{{ID: 1, Name: "studio", Type: engine.TypeOMLX, BaseURL: url}}, nil)
		ws, _ := oneServer(t)
		withHostReading(t, ws, host.Reading{CPUPct: 97, GPUPct: 3, MemUsed: 95, MemTotal: 100, DiskUsed: -1, DiskTotal: -1})
		var keys []string
		for _, f := range ws.whySlow(o).Findings {
			keys = append(keys, f.Key)
		}
		if got := strings.Join(keys, " "); got != want {
			t.Errorf("%s: findings %q, want %q", url, got, want)
		}
	}
}

func TestSlowFactsLeaveOutWhatIsUnknown(t *testing.T) {
	o := omlx.Overview{State: omlx.StateRunning, Kind: omlx.KindOMLX, PressureLevel: "hard", Models: []omlx.LoadedModel{
		{ID: "kept", Pinned: true, IdleSeconds: 9999, ResidentBytes: 40e9}, {ID: "unsaid", IdleSeconds: -1, ResidentBytes: 40e9},
		{ID: "idle", IdleSeconds: 9999, ResidentBytes: 40e9}, {ID: "coming", Loading: true}}}
	f := slowFacts(o, host.Reading{CPUPct: -1, GPUPct: -1, MemUsed: -1, MemTotal: 5}, nil)
	if f.CachePct >= 0 || f.MemPct >= 0 || f.CPU >= 0 || f.GPU >= 0 {
		t.Errorf("facts = %+v, want unread figures negative", f)
	}
	if f.Pressure != "" { // the guard is off: its level says nothing
		t.Errorf("pressure = %q", f.Pressure)
	}
	if len(f.Idle) != 1 || f.Idle[0].ID != "idle" || f.Loaded != 3 || f.Loading != 1 {
		t.Errorf("idle = %+v, loaded %d, loading %d", f.Idle, f.Loaded, f.Loading)
	}
}

func TestNoWhySlowCardWhenDown(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withLiveEngines(t, omlxAnswers(t, nil))
	for _, id := range []string{"1", "2"} { // an oMLX that is down, and another kind of engine
		if got := slowCard(t, serveEngines(t, adminGet(t, "/admin/engines/"+id+"/overview")).Body.String()); got != "" {
			t.Errorf("engine %s: card = %s", id, got)
		}
	}
	ws, _ := oneServer(t)
	if v := ws.whySlow(omlx.Overview{State: omlx.StateRunning, Kind: omlx.KindOpenAICompat}); v != nil {
		t.Errorf("a card for an OpenAI-compatible engine: %+v", v)
	}
}

func TestDailyCheckListsSlowness(t *testing.T) {
	in := healthy()
	in.Snap.Engines[0].Reading.Active = 2
	in.Snap.Engines[0].Reading.Waiting = 4
	in.Snap.Engines[0].Reading.Pressure = "hard"
	in.Snap.Host.CPUPct, in.Snap.Host.GPUPct, in.Snap.Host.MemUsed, in.Snap.Host.Thermal = 97, 4, 96*gib, "warning"
	in.Speeds = map[int][]diagnose.Speed{1: {{Model: "small", Now: 30, Best: 80}}}
	c := buildDailyCheck(in)
	if c.AlertCount != 0 || c.AlertCritical || c.Headline != "Everything is running." {
		t.Errorf("headline %q, %d alerts", c.Headline, c.AlertCount)
	}
	if len(c.Attention) != 2 {
		t.Fatalf("attention = %+v, want slower and cpu", c.Attention)
	}
	a := c.Attention[0]
	if a.Severity != "info" || a.Text != "small is slower than usual on oMLX" || !strings.HasPrefix(a.Evidence, "30 tok/s in the last hour, against 80") ||
		a.Action != (Action{Label: "Open the engine", Href: "/admin/engines?engine=1"}) {
		t.Errorf("slower = %+v", a)
	}
	if b := c.Attention[1]; b.Text != "The CPU is busy but the GPU is not" || b.Severity != "info" {
		t.Errorf("cpu = %+v", b)
	}
}

func TestDailyCheckLeavesSlownessOut(t *testing.T) {
	slow := map[int][]diagnose.Speed{1: {{Model: "small", Now: 30, Best: 80}}, 2: {{Model: "small", Now: 30, Best: 80}}}
	down := healthy()
	down.Snap.Engines, down.Speeds = []monitor.EngineStatus{downStatus(localOMLX, at(15, 10, 0), brewLoaded)}, slow
	if c := buildDailyCheck(down); len(c.Attention) != 0 {
		t.Errorf("an engine that is down: %+v", c.Attention)
	}
	late := healthy() // the readings are too old to say what the Mac is doing now
	late.Interval, late.Snap.At = 15*time.Second, dcNow.Add(-5*time.Minute)
	late.Snap.Engines[0].Reading.Active = 1
	late.Snap.Host.CPUPct, late.Snap.Host.GPUPct = 97, 4
	if c := buildDailyCheck(late); len(c.Attention) != 0 {
		t.Errorf("old readings: %+v", c.Attention)
	}
	remote := healthy() // the CPU is this Mac's, the engine is not on it
	remote.Snap.Engines[0].Config = remoteOMLX
	remote.Snap.Engines[0].Reading.Active = 1
	remote.Snap.Host.CPUPct, remote.Snap.Host.GPUPct = 97, 4
	if c := buildDailyCheck(remote); len(c.Attention) != 0 {
		t.Errorf("a remote engine: %+v", c.Attention)
	}
}

// The request log is asked for each oMLX engine, by the name it logs under.
func TestDashboardReadsModelSpeeds(t *testing.T) {
	withTestDB(t)
	now := time.Now()
	for i, tps := range map[time.Duration]int{5 * time.Minute: 20, 5 * time.Hour: 90} {
		for range 3 {
			if _, err := db.Exec(`INSERT INTO request_logs(ts, method, path, client_ip, status_code, engine_name, model_served, streamed, ttft_ms, duration_ms, out_tokens)
				VALUES (?, 'POST', '/v1/chat/completions', '10.0.0.1', 200, 'oMLX', 'small', 1, 100, 1100, ?)`, now.Add(-i).UTC().Format(time.RFC3339), tps); err != nil {
				t.Fatal(err)
			}
		}
	}
	ws, _ := oneServer(t)
	got := ws.modelSpeeds([]monitor.EngineStatus{{Config: localOMLX}, {Config: remoteOMLX}}, now)
	if len(got) != 1 || len(got[1]) != 1 || got[1][0] != (diagnose.Speed{Model: "small", Now: 20, Best: 90}) {
		t.Errorf("speeds = %+v", got)
	}
}
