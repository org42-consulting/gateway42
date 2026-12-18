package web

import (
	"gateway42/internal/diagnose"
	"gateway42/internal/engine"
	"gateway42/internal/host"
	"gateway42/internal/monitor"
	"gateway42/internal/omlx"
	"log/slog"
	"time"
)

// "Why is it slow?": the Overview's card, and what the dashboard takes from it.

// unreadHost is a reading of this Mac in which nothing could be read.
var unreadHost = host.Reading{CPUPct: -1, GPUPct: -1, MemUsed: -1, MemTotal: -1}

// SlowView is the Overview's "Why is it slow?" card.
type SlowView struct {
	Verdict  string
	Findings []diagnose.Finding
}

// OverviewView is the Overview tab: the engine's live state, and why it may
// be slow.
type OverviewView struct {
	omlx.Overview
	Slow   *SlowView  // nil for an engine that does not answer or is no oMLX
	Images *ImageView // an image engine's Overview; nil for the others
}

func (ws *Server) overviewView(o omlx.Overview) *OverviewView {
	v := &OverviewView{Overview: o, Slow: ws.whySlow(o)}
	if o.Kind == omlx.KindImage {
		v.Images = ws.imageView(o, time.Now())
	}
	return v
}

// whySlow weighs engine o's readings, this Mac's when the engine runs on it,
// and the speed of its models. nil when there is nothing to weigh.
func (ws *Server) whySlow(o omlx.Overview) *SlowView {
	if o.State != omlx.StateRunning || o.Kind != omlx.KindOMLX {
		return nil
	}
	now, mac := time.Now(), unreadHost
	for _, c := range ws.engines.Configs() {
		if c.ID == o.EngineID && host.IsLocalURL(c.BaseURL) {
			mac = ws.freshHost(now)
		}
	}
	fs := diagnose.Analyze(slowFacts(o, mac, ws.speedsOf(o.EngineName, now)))
	return &SlowView{Verdict: diagnose.Verdict(fs), Findings: fs}
}

// freshHost is the monitor's last reading of this Mac, unread when it is
// older than two ticks.
func (ws *Server) freshHost(now time.Time) host.Reading {
	if ws.monitor == nil {
		return unreadHost
	}
	s := ws.monitor.Latest()
	if !s.HasHost || now.Sub(s.At) > 2*ws.monitor.Interval() {
		return unreadHost
	}
	return s.Host
}

// speedsOf is each model's speed on an engine, from the request log. Without
// it there is no finding, which is logged.
func (ws *Server) speedsOf(engineName string, now time.Time) []diagnose.Speed {
	list, err := ws.store.ModelSpeeds(engineName, now)
	if err != nil {
		slog.Error("model speeds", "engine", engineName, "err", err)
	}
	var out []diagnose.Speed
	for _, s := range list {
		out = append(out, diagnose.Speed(s))
	}
	return out
}

// modelSpeeds is speedsOf for every oMLX engine that has any, by engine id.
func (ws *Server) modelSpeeds(engines []monitor.EngineStatus, now time.Time) map[int][]diagnose.Speed {
	out := map[int][]diagnose.Speed{}
	for _, e := range engines {
		if e.Config.Type != engine.TypeOMLX {
			continue
		}
		if s := ws.speedsOf(e.Config.Name, now); len(s) > 0 {
			out[e.Config.ID] = s
		}
	}
	return out
}

// slowFacts puts the readings in the rules' terms.
func slowFacts(o omlx.Overview, mac host.Reading, speeds []diagnose.Speed) diagnose.Facts {
	f := diagnose.Facts{Active: o.Active, Waiting: o.Waiting, CachePct: -1, MemUsed: o.MemUsed, MemSoft: o.SoftBytes, Speeds: speeds}
	if o.RatesKnown {
		f.CachePct, f.Requests = o.CachePct, o.TotalRequests
	}
	if o.PressureEnabled {
		f.Pressure = o.PressureLevel
	}
	for _, m := range o.Models {
		if m.Loading {
			f.Loading++
			continue
		}
		f.Loaded++
		if !m.Pinned && m.IdleSeconds >= 0 { // pinned is a choice to keep it loaded
			f.Idle = append(f.Idle, diagnose.Idle{ID: m.ID, Seconds: m.IdleSeconds, Bytes: m.ResidentBytes})
		}
	}
	return withMac(f, mac)
}

func withMac(f diagnose.Facts, mac host.Reading) diagnose.Facts {
	f.CPU, f.GPU, f.MemPct, f.Thermal = mac.CPUPct, mac.GPUPct, -1, mac.Thermal
	if mac.MemUsed >= 0 && mac.MemTotal > 0 {
		f.MemPct = float64(mac.MemUsed) / float64(mac.MemTotal) * 100
	}
	return f
}

// slowItems is what the daily check takes from the rules: a model that is
// slower than usual, and a CPU some other program keeps busy. Queues, memory
// and heat have alerts of their own.
func slowItems(in dailyInput) []AttentionItem {
	fresh := staleNote(in.Snap.At, in.Interval, in.Now, in.Loc) == ""
	var out []AttentionItem
	seenCPU := false // it is one Mac, whichever engine runs on it
	for _, e := range in.Snap.Engines {
		if e.Config.Type != engine.TypeOMLX || e.Reading.State != "running" {
			continue
		}
		f := diagnose.Facts{CachePct: -1, Speeds: in.Speeds[e.Config.ID]}
		mac := unreadHost
		if fresh && in.Snap.HasHost && host.IsLocalURL(e.Config.BaseURL) {
			mac, f.Active = in.Snap.Host, e.Reading.Active
		}
		for _, d := range diagnose.Analyze(withMac(f, mac)) {
			text := d.Title
			switch {
			case d.Key == "slower":
				text += " on " + e.Config.Name
			case d.Key == "cpu" && !seenCPU:
				seenCPU = true
			default:
				continue
			}
			out = append(out, AttentionItem{Severity: "info", Text: text, Evidence: d.Detail + " " + d.Hint,
				Action: engineAction(e.Config.ID)})
		}
	}
	return out
}
