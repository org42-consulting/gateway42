package omlx

import (
	"context"
	"encoding/json"
	"gateway42/internal/engine"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// The live overview of an OpenAI-compatible engine that is not oMLX. Such a
// server has none of oMLX's admin routes; what it shares is /v1/models, and
// usually /health and /metrics. CompatSnapshot reads those three leniently:
// a /health or /metrics that is missing or not JSON (vLLM and llama.cpp
// serve Prometheus text) costs only the figures it would have given.
// MTPLX (https://mtplx.com/docs/api/) answers both with JSON, which gives
// load, per-request speed and memory.

// Kinds of overview: which snapshot made it, and so which figures it has.
const (
	KindOMLX         = "omlx"
	KindOpenAICompat = "openai_compat"
)

// maxCompatBody bounds a /health or /metrics read; MTPLX's /health is ~60 KB.
const maxCompatBody = 4 << 20

// TurnStats is what an engine reports about the requests it served:
// MTPLX's /metrics keeps the last 32, /health counts them since start.
type TurnStats struct {
	Count          int     `json:"count"` // requests in the window
	CountsKnown    bool    `json:"counts_known"`
	Completed      int     `json:"completed"` // since start
	Cancelled      int     `json:"cancelled"` // since start
	LastRequestAt  float64 `json:"last_request_at,omitempty"`
	AvgTTFT        float64 `json:"avg_ttft_s"` // seconds, over the window
	AcceptPct      float64 `json:"accept_pct"` // MTP drafts accepted, 0-100; 0 without drafts
	Drafted        int     `json:"drafted"`    // MTP drafted tokens over the window
	GenerationMode string  `json:"generation_mode,omitempty"`
	ContextWindow  int64   `json:"context_window,omitempty"`
	Thermal        string  `json:"thermal,omitempty"`
	Last           *Turn   `json:"last,omitempty"`
}

// Turn is one served request.
type Turn struct {
	At               time.Time `json:"at"`
	PromptTokens     int       `json:"prompt_tokens"`
	CachedTokens     int       `json:"cached_tokens"`
	CompletionTokens int       `json:"completion_tokens"`
	PrefillTPS       float64   `json:"prefill_tps"`
	DecodeTPS        float64   `json:"decode_tps"`
	TTFT             float64   `json:"ttft_s"`
	FinishReason     string    `json:"finish_reason,omitempty"`
	PeakMemory       int64     `json:"peak_memory"`
}

// SinceLast is how many seconds ago the last request finished; 0 when not
// known.
func (t *TurnStats) SinceLast() float64 {
	at := t.LastRequestAt
	if t.Last != nil && !t.Last.At.IsZero() {
		at = float64(t.Last.At.UnixNano()) / 1e9
	}
	if at <= 0 {
		return 0
	}
	return max(float64(time.Now().UnixNano())/1e9-at, 0)
}

// ContextLabel is ContextWindow for display: "1M", "128K" or the count.
func (t *TurnStats) ContextLabel() string {
	n := t.ContextWindow
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return strconv.FormatInt(n>>20, 10) + "M"
	case n >= 1<<10 && n%(1<<10) == 0:
		return strconv.FormatInt(n>>10, 10) + "K"
	}
	return strconv.FormatInt(n, 10)
}

// AvgTTFTMS is AvgTTFT in milliseconds, for display.
func (t *TurnStats) AvgTTFTMS() float64 { return t.AvgTTFT * 1000 }

// TTFTMS is TTFT in milliseconds, for display.
func (t *Turn) TTFTMS() float64 { return t.TTFT * 1000 }

// compatHealth is the part of a /health answer CompatSnapshot reads. Every
// field is optional: other servers answer with less, or with no JSON.
type compatHealth struct {
	Model             string   `json:"model"`
	GenerationMode    string   `json:"generation_mode"`
	ActiveRequests    *int     `json:"active_requests"`
	RequestsCompleted *int     `json:"requests_completed"`
	RequestsCancelled int      `json:"requests_cancelled"`
	IdleSeconds       *float64 `json:"idle_seconds"`
	LastRequestAt     float64  `json:"last_request_at"`
	ContextWindow     int64    `json:"context_window"`
	Chip              string   `json:"chip"`
	UnifiedMemory     int64    `json:"unified_memory_bytes"`
	Thermal           struct {
		Level string `json:"level"`
	} `json:"thermal_pressure"`
	Startup struct {
		StartedAt float64 `json:"started_at"`
	} `json:"startup"`
	MemoryPlan struct {
		UsableBytes  int64 `json:"usable_bytes"`
		WeightsBytes int64 `json:"model_weights_bytes"`
	} `json:"memory_plan"`
	MetalCaps struct {
		LimitBytes int64 `json:"memory_limit_bytes"`
	} `json:"metal_memory_caps"`
}

// compatTurn is one request record in MTPLX's /metrics.
type compatTurn struct {
	PromptTokens     int     `json:"prompt_tokens"`
	CachedTokens     int     `json:"cached_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	PrefillTPS       float64 `json:"prefill_tok_s"`
	DecodeTPS        float64 `json:"decode_tok_s"`
	TTFT             float64 `json:"ttft_s"`
	AcceptedDrafts   int     `json:"accepted_drafts"`
	DraftedTokens    int     `json:"drafted_tokens"`
	FinishReason     string  `json:"finish_reason"`
	CompletedAt      float64 `json:"completed_at_s"`
	ActiveMemory     int64   `json:"active_memory_bytes"`
	PeakMemory       int64   `json:"peak_memory_bytes"`
}

type compatMetrics struct {
	Latest *compatTurn    `json:"latest"`
	Recent []compatTurn   `json:"recent"`
	Tools  map[string]any `json:"tool_parse_counters"`
}

type compatModels struct {
	Data []struct {
		ID string `json:"id"`
	} `json:"data"`
}

// fetchRaw GETs path and returns its body when the answer is 2xx.
func fetchRaw(ctx context.Context, a *engine.OpenAICompatAdapter, path string) (call, []byte) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	t0 := time.Now()
	resp, err := engine.OMLXRequest(ctx, a, http.MethodGet, path, nil)
	if err != nil {
		return call{latency: time.Since(t0), err: err}, nil
	}
	defer resp.Body.Close()
	c := call{status: resp.StatusCode}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxCompatBody))
		c.err = &engine.UpstreamStatusError{Status: resp.StatusCode}
		c.latency = time.Since(t0)
		return c, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCompatBody))
	c.latency, c.err = time.Since(t0), err
	return c, body
}

// CompatSnapshot reads an OpenAI-compatible engine's live state: its three
// calls run at once, each bounded by fetchTimeout.
func CompatSnapshot(ctx context.Context, id int, name string, a *engine.OpenAICompatAdapter) Overview {
	paths := []string{"/health", "/v1/models", "/metrics"}
	calls := make([]call, len(paths))
	bodies := make([][]byte, len(paths))
	var wg sync.WaitGroup
	for i, p := range paths {
		wg.Go(func() { calls[i], bodies[i] = fetchRaw(ctx, a, p) })
	}
	wg.Wait()
	health, models, metrics := calls[0], calls[1], calls[2]

	o := Overview{EngineID: id, EngineName: name, Kind: KindOpenAICompat, FetchedAt: time.Now(), Errors: map[string]string{}}
	// A route the server does not have is no failure: only list a check
	// that answered, or that failed for another reason.
	for i, c := range calls {
		if c.status != http.StatusNotFound || i == 1 {
			o.Checks = append(o.Checks, c.check(paths[i]))
		}
	}

	switch {
	case models.rejected():
		o.State = StateAuth
	case models.err == nil || health.err == nil:
		o.State = StateRunning
	default:
		o.State = StateDown
		o.Errors["status"] = models.message()
	}

	var h compatHealth
	hasHealth := health.err == nil && json.Unmarshal(bodies[0], &h) == nil
	var m compatMetrics
	hasMetrics := metrics.err == nil && json.Unmarshal(bodies[2], &m) == nil && (m.Latest != nil || m.Recent != nil)
	switch {
	case hasMetrics || (hasHealth && h.GenerationMode != ""):
		o.Server = "MTPLX"
	case health.err == nil && LooksLikeImageHealth(bodies[0]):
		// mfluxible saved as OpenAI-compatible; the monitor switches it.
		o.Server = "mfluxible"
	}

	if hasHealth {
		if h.ActiveRequests != nil {
			o.Active = *h.ActiveRequests
		}
		if h.Startup.StartedAt > 0 {
			o.UptimeSeconds = float64(time.Now().UnixNano())/1e9 - h.Startup.StartedAt
		}
		o.MemUsed = h.MemoryPlan.WeightsBytes
		o.MemCeiling = h.MetalCaps.LimitBytes
		if o.MemCeiling == 0 {
			o.MemCeiling = h.MemoryPlan.UsableBytes
		}
		if h.Chip != "" {
			o.Device = &DeviceInfo{ChipName: h.Chip, MemoryGB: int(h.UnifiedMemory >> 30)}
		}
	}

	if models.err == nil {
		var ml compatModels
		if err := json.Unmarshal(bodies[1], &ml); err != nil {
			o.Errors["models"] = "unreadable /v1/models: " + err.Error()
		}
		for _, d := range ml.Data {
			lm := LoadedModel{ID: d.ID, Listed: true}
			// A server that reports load for itself serves one model at a
			// time (MTPLX does): that load is the model's.
			if len(ml.Data) == 1 && hasHealth && h.ActiveRequests != nil && h.IdleSeconds != nil {
				lm.Listed, lm.Active, lm.IdleSeconds = false, *h.ActiveRequests, *h.IdleSeconds
			}
			o.Models = append(o.Models, lm)
		}
	} else if o.State != StateDown {
		o.Errors["models"] = models.message()
	}

	if hasHealth || hasMetrics {
		o.Turns = turnStats(h, hasHealth, m)
		if m.Latest != nil && m.Latest.ActiveMemory > 0 {
			o.MemUsed = m.Latest.ActiveMemory
		}
		if len(m.Recent) > 0 {
			o.RatesKnown = true
			var cached, prompt int
			for _, t := range m.Recent {
				o.GenTPS += t.DecodeTPS
				o.PrefillTPS += t.PrefillTPS
				cached += t.CachedTokens
				prompt += t.PromptTokens
			}
			n := float64(len(m.Recent))
			o.GenTPS, o.PrefillTPS = o.GenTPS/n, o.PrefillTPS/n
			if prompt > 0 {
				o.CachePct = float64(cached) * 100 / float64(prompt)
			}
		}
	}

	o.Mem = MemStateFor(o.MemUsed, o.MemCeiling, 0, 0, false)
	if len(o.Errors) == 0 {
		o.Errors = nil
	}
	return o
}

// turnStats sums what /health and /metrics say about served requests.
func turnStats(h compatHealth, hasHealth bool, m compatMetrics) *TurnStats {
	ts := &TurnStats{Count: len(m.Recent)}
	if hasHealth {
		if h.RequestsCompleted != nil {
			ts.CountsKnown, ts.Completed, ts.Cancelled = true, *h.RequestsCompleted, h.RequestsCancelled
		}
		ts.LastRequestAt, ts.GenerationMode, ts.ContextWindow, ts.Thermal = h.LastRequestAt, h.GenerationMode, h.ContextWindow, h.Thermal.Level
	}
	var accepted int
	for _, t := range m.Recent {
		ts.AvgTTFT += t.TTFT
		accepted += t.AcceptedDrafts
		ts.Drafted += t.DraftedTokens
	}
	if ts.Count > 0 {
		ts.AvgTTFT /= float64(ts.Count)
	}
	if ts.Drafted > 0 {
		ts.AcceptPct = float64(accepted) * 100 / float64(ts.Drafted)
	}
	if l := m.Latest; l != nil {
		sec := int64(l.CompletedAt)
		ts.Last = &Turn{At: time.Unix(sec, int64((l.CompletedAt-float64(sec))*1e9)),
			PromptTokens: l.PromptTokens, CachedTokens: l.CachedTokens, CompletionTokens: l.CompletionTokens,
			PrefillTPS: l.PrefillTPS, DecodeTPS: l.DecodeTPS, TTFT: l.TTFT, FinishReason: l.FinishReason, PeakMemory: l.PeakMemory}
	}
	if !ts.CountsKnown && ts.Count == 0 && ts.Last == nil && ts.GenerationMode == "" {
		return nil
	}
	return ts
}
