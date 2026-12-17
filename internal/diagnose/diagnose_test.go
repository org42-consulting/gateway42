package diagnose

import (
	"strings"
	"testing"
)

// healthy is a quiet, ordinary box; each test changes one thing.
func healthy() Facts {
	return Facts{Loaded: 1, CachePct: 95, Requests: 100, Pressure: "ok", CPU: 10, GPU: 5, MemPct: 50, Thermal: "nominal",
		Speeds: []Speed{{Model: "m", Now: 40, Best: 42}}}
}

func find(fs []Finding, key string) *Finding {
	for i := range fs {
		if fs[i].Key == key {
			return &fs[i]
		}
	}
	return nil
}

func TestAnalyzeHealthyHasNothingToSay(t *testing.T) {
	fs := Analyze(healthy())
	if len(fs) != 0 || Verdict(fs) != "Nothing in the readings explains slowness." {
		t.Errorf("findings = %+v, verdict %q", fs, Verdict(fs))
	}
}

func TestAnalyzeEachRule(t *testing.T) {
	for _, c := range []struct {
		key    string
		change func(*Facts)
		title  string
		detail string
		level  Level
	}{
		{"queue", func(f *Facts) { f.Waiting, f.Active = 3, 2 }, "Requests are waiting", "3 waiting while 2 are being answered", Warn},
		{"loading", func(f *Facts) { f.Loading = 1 }, "A model is loading", "1 model is loading", Info},
		{"pressure", func(f *Facts) { f.Pressure, f.MemUsed, f.MemSoft = "soft", 41e9, 40e9 }, "Model memory is above its soft limit", "41.0 GB in use; the soft limit is 40.0 GB", Warn},
		{"pressure", func(f *Facts) { f.Pressure = "hard" }, "Model memory is at its hard limit", "oMLX reports memory pressure: hard", Crit},
		{"memory", func(f *Facts) { f.MemPct = 93 }, "The Mac is short of memory", "93%", Warn},
		{"thermal", func(f *Facts) { f.Thermal = "warning" }, "The Mac is hot and slowing itself down", "macOS", Crit},
		{"slower", func(f *Facts) { f.Speeds = []Speed{{"m", 15, 40}} }, "m is slower than usual", "15 tok/s in the last hour, against 40 in its best hour of the day before", Warn},
		{"cpu", func(f *Facts) { f.CPU, f.GPU, f.Active = 95, 5, 1 }, "The CPU is busy but the GPU is not", "CPU 95%, GPU 5%", Warn},
		{"gpu", func(f *Facts) { f.GPU, f.Active = 98, 2 }, "The GPU is fully used", "GPU 98% with 2 requests running", Info},
		{"cache", func(f *Facts) { f.CachePct, f.Requests = 20, 200 }, "The prompt cache rarely helps", "20% of the prompt tokens", Info},
	} {
		f := healthy()
		c.change(&f)
		fs := Analyze(f)
		got := find(fs, c.key)
		if len(fs) != 1 || got == nil {
			t.Errorf("%s: findings = %+v, want it alone", c.key, fs)
			continue
		}
		if got.Level != c.level || got.Title != c.title || !strings.Contains(got.Detail, c.detail) || got.Hint == "" {
			t.Errorf("%s = %+v", c.key, *got)
		}
	}
}

// At the edge of each threshold the rule says nothing.
func TestAnalyzeThresholds(t *testing.T) {
	for name, change := range map[string]func(*Facts){
		"memory 89%":                func(f *Facts) { f.MemPct = 89 },
		"half the speed":            func(f *Facts) { f.Speeds = []Speed{{"m", 20, 40}} },
		"cpu 84%":                   func(f *Facts) { f.CPU, f.GPU, f.Active = 84, 5, 1 },
		"gpu works too":             func(f *Facts) { f.CPU, f.GPU, f.Active = 95, 20, 1 },
		"gpu busy, no request":      func(f *Facts) { f.GPU = 98 },
		"cache at half":             func(f *Facts) { f.CachePct = 50 },
		"too few requests to judge": func(f *Facts) { f.CachePct, f.Requests = 10, 19 },
		"pressure said normally":    func(f *Facts) { f.Pressure = "normal" },
	} {
		f := healthy()
		change(&f)
		if fs := Analyze(f); len(fs) != 0 {
			t.Errorf("%s: %+v", name, fs)
		}
	}
}

func TestUnknownReadingsFireNothing(t *testing.T) {
	f := Facts{CPU: -1, GPU: -1, MemPct: -1, CachePct: -1, Requests: 500, Active: 3}
	if fs := Analyze(f); len(fs) != 0 {
		t.Errorf("findings = %+v", fs)
	}
	f.CPU = 99 // and the GPU still unknown
	if fs := Analyze(f); len(fs) != 0 {
		t.Errorf("a CPU finding without a GPU reading: %+v", fs)
	}
}

// Without a request running, a busy CPU slows no answer.
func TestCPURuleNeedsARunningRequest(t *testing.T) {
	f := healthy()
	f.CPU, f.GPU = 99, 2
	if fs := Analyze(f); len(fs) != 0 {
		t.Errorf("findings = %+v", fs)
	}
}

func TestAnalyzeIdleModels(t *testing.T) {
	f := healthy()
	f.Loaded, f.Idle = 2, []Idle{{"big-idle", 3 * 3600, 40e9}}
	if fs := Analyze(f); len(fs) != 0 {
		t.Errorf("an idle model is harmless while memory is fine: %+v", fs)
	}
	f.Pressure = "soft"
	got := find(Analyze(f), "idle")
	if got == nil || got.Title != "big-idle is idle but holds memory" || got.Detail != "Not used for 3 hours, 40.0 GB in memory." || got.Level != Info {
		t.Errorf("idle = %+v", got)
	}
	f.Idle = []Idle{{"tiny", 7200, 1e9}, {"recent", 60, 40e9}}
	if got := find(Analyze(f), "idle"); got != nil {
		t.Errorf("small or recently used: %+v", got)
	}
	// Unloading the only model helps nobody.
	f.Loaded, f.Idle = 1, []Idle{{"only", 7200, 40e9}}
	if got := find(Analyze(f), "idle"); got != nil {
		t.Errorf("the only model: %+v", got)
	}
}

func TestAnalyzeOrderAndVerdict(t *testing.T) {
	f := healthy()
	f.GPU, f.Active, f.Waiting, f.Pressure = 99, 1, 2, "hard" // info, warn, crit
	fs := Analyze(f)
	if len(fs) != 3 || fs[0].Key != "pressure" || fs[1].Key != "queue" || fs[2].Key != "gpu" {
		t.Fatalf("order = %+v", fs)
	}
	for want, fs := range map[string][]Finding{
		"Fix this first: Hot.":                          {{Level: Crit, Title: "Hot"}, {Level: Warn, Title: "Queue"}},
		"Fix these 2 first. The worst: Hot.":            {{Level: Crit, Title: "Hot"}, {Level: Crit, Title: "Full"}},
		"The likely cause: Queue.":                      {{Level: Warn, Title: "Queue"}, {Level: Info, Title: "GPU"}},
		"2 likely causes. The first: Queue.":            {{Level: Warn, Title: "Queue"}, {Level: Warn, Title: "CPU"}},
		"Nothing is wrong. This is what keeps it busy:": {{Level: Info, Title: "GPU"}},
	} {
		if got := Verdict(fs); got != want {
			t.Errorf("verdict = %q, want %q", got, want)
		}
	}
}
