// Package diagnose answers "why is it slow?" from readings gateway42 already
// has. It applies a fixed set of rules and returns findings, worst first. Every
// finding carries its evidence and what to try, and nothing is guessed: with
// nothing wrong in the readings it says so. Ported from omlx-manager.
package diagnose

import (
	"fmt"
	"slices"
)

// Level ranks a finding.
type Level int

const (
	Info Level = iota
	Warn
	Crit
)

func (l Level) String() string { return [...]string{"info", "warn", "crit"}[l] }

// Finding is one thing that could explain slowness.
type Finding struct {
	Key                 string // the rule: "loading", "queue", "pressure", "memory", "thermal", "slower", "cpu", "gpu", "cache", "idle"
	Level               Level
	Title, Detail, Hint string // what it is, the evidence, what to try
}

// Speed is a model's output speed in tok/s: now, and at its best lately.
type Speed struct {
	Model     string
	Now, Best float64
}

// Idle is a model in memory that has not been used for a while.
type Idle struct {
	ID      string
	Seconds float64
	Bytes   int64
}

// Facts is everything the rules look at. A rule never fires on a reading that
// is unknown.
type Facts struct {
	Active, Waiting, Loading, Loaded int
	CachePct                         float64 // negative = unknown
	Requests                         int64   // what CachePct is measured over
	Pressure                         string  // oMLX's level; "" = unknown
	MemUsed, MemSoft                 int64   // model memory; MemSoft 0 = unknown
	CPU, GPU, MemPct                 float64 // of the Mac, percent; negative = unknown
	Thermal                          string  // "nominal", "warning"; "" = unknown
	Speeds                           []Speed
	Idle                             []Idle
}

// Analyze applies every rule: worst first, else in the order of the rules.
func Analyze(f Facts) []Finding {
	var out []Finding
	add := func(key string, l Level, title, detail, hint string) {
		out = append(out, Finding{key, l, title, detail, hint})
	}

	if f.Loading > 0 {
		is := "1 model is loading"
		if f.Loading > 1 {
			is = fmt.Sprintf("%d models are loading", f.Loading)
		}
		add("loading", Info, "A model is loading", is+"; requests for it wait until it is in memory.",
			"Wait for it, or use a model that is already loaded.")
	}
	if f.Waiting > 0 {
		add("queue", Warn, "Requests are waiting",
			fmt.Sprintf("%d waiting while %d are being answered.", f.Waiting, f.Active),
			"oMLX answers a limited number at once (max_concurrent_requests in its Settings). Wait, or raise it if the Mac has memory to spare.")
	}
	hard := f.Pressure == "hard" || f.Pressure == "critical"
	soft := f.Pressure == "soft" || f.Pressure == "warning"
	switch {
	case hard:
		add("pressure", Crit, "Model memory is at its hard limit", pressureDetail(f),
			"oMLX unloads models or refuses requests to stay inside memory. Unload a model you are not using on the Models tab.")
	case soft:
		add("pressure", Warn, "Model memory is above its soft limit", pressureDetail(f),
			"oMLX is freeing cache and holding work back. Unload an idle model on the Models tab, or use a smaller one.")
	}
	if f.MemPct >= 90 {
		add("memory", Warn, "The Mac is short of memory", fmt.Sprintf("%.0f%% of its memory is used.", f.MemPct),
			"macOS compresses and swaps memory then, which slows everything. Quit other large apps, or unload a model.")
	}
	if f.Thermal == "warning" {
		add("thermal", Crit, "The Mac is hot and slowing itself down", "macOS reports a speed limit because of heat.",
			"Let it cool down, give it more air, or send it less work.")
	}
	for _, s := range f.Speeds {
		if s.Now > 0 && s.Now < 0.5*s.Best {
			add("slower", Warn, s.Model+" is slower than usual",
				fmt.Sprintf("%.0f tok/s in the last hour, against %.0f in its best hour of the day before.", s.Now, s.Best),
				"Requests that run at the same time share the speed. If there were no more than usual, something else may be using the GPU or memory: see the System page.")
		}
	}
	if f.CPU >= 85 && f.GPU >= 0 && f.GPU < 20 && f.Active > 0 {
		add("cpu", Warn, "The CPU is busy but the GPU is not", fmt.Sprintf("CPU %.0f%%, GPU %.0f%%.", f.CPU, f.GPU),
			"Models run on the GPU, so another program is probably taking the CPU. Activity Monitor on the Mac shows which.")
	}
	if f.GPU >= 95 && f.Active > 0 {
		requests := "1 request"
		if f.Active > 1 {
			requests = fmt.Sprintf("%d requests", f.Active)
		}
		add("gpu", Info, "The GPU is fully used", fmt.Sprintf("GPU %.0f%% with %s running.", f.GPU, requests),
			"That is what this Mac can do; more requests at once will not make it faster.")
	}
	if f.CachePct >= 0 && f.CachePct < 50 && f.Requests >= 20 {
		add("cache", Info, "The prompt cache rarely helps",
			fmt.Sprintf("%.0f%% of the prompt tokens came from the cache, over %d requests.", f.CachePct, f.Requests),
			"Long prompts are read again from the start. It helps when an app keeps the beginning of its prompt the same.")
	}
	// An idle model matters only while something else is short of memory.
	if f.Loaded > 1 && (hard || soft || f.MemPct >= 85) {
		for _, m := range f.Idle {
			if m.Seconds >= 1800 && m.Bytes >= 8<<30 {
				add("idle", Info, m.ID+" is idle but holds memory",
					fmt.Sprintf("Not used for %s, %s in memory.", roughly(m.Seconds), gb(m.Bytes)),
					"Unload it on the Models tab to make room for the one you are using.")
			}
		}
	}

	slices.SortStableFunc(out, func(a, b Finding) int { return int(b.Level) - int(a.Level) })
	return out
}

func pressureDetail(f Facts) string {
	if f.MemSoft > 0 {
		return fmt.Sprintf("%s in use; the soft limit is %s.", gb(f.MemUsed), gb(f.MemSoft))
	}
	return "oMLX reports memory pressure: " + f.Pressure + "."
}

func gb(n int64) string { return fmt.Sprintf("%.1f GB", float64(n)/1e9) }

// roughly is a time from half an hour up: "45 minutes", "3 hours".
func roughly(sec float64) string {
	if sec < 5400 {
		return fmt.Sprintf("%.0f minutes", sec/60)
	}
	return fmt.Sprintf("%.0f hours", sec/3600)
}

// Verdict is the one line above the findings.
func Verdict(fs []Finding) string {
	if len(fs) == 0 {
		return "Nothing in the readings explains slowness."
	}
	n := 0
	for _, f := range fs {
		if f.Level == fs[0].Level {
			n++
		}
	}
	switch {
	case fs[0].Level == Info:
		return "Nothing is wrong. This is what keeps it busy:"
	case fs[0].Level == Crit && n == 1:
		return "Fix this first: " + fs[0].Title + "."
	case fs[0].Level == Crit:
		return fmt.Sprintf("Fix these %d first. The worst: %s.", n, fs[0].Title)
	case n == 1:
		return "The likely cause: " + fs[0].Title + "."
	}
	return fmt.Sprintf("%d likely causes. The first: %s.", n, fs[0].Title)
}
