package omlx

import (
	"context"
	"errors"
	"gateway42/internal/engine"
	"io"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"
)

// State is the headline answer to "is this oMLX server working?".
type State string

const (
	StateRunning State = "running"
	StateDown    State = "down" // /health did not answer 2xx
	StateAuth    State = "auth" // answers, but rejects the engine's API key
)

// MemState grades model memory against oMLX's pressure thresholds.
type MemState string

const (
	MemOK   MemState = "ok"
	MemSoft MemState = "soft"
	MemHard MemState = "hard"
)

// Check is one endpoint probe: OK or not, and how long it took.
type Check struct {
	Path      string `json:"path"`
	OK        bool   `json:"ok"`
	Status    int    `json:"status"` // 0 when the request itself failed
	LatencyMS int64  `json:"latency_ms"`
	Err       string `json:"err,omitempty"`
}

// LoadedModel is a model in memory (or being loaded) and what it is doing.
type LoadedModel struct {
	ID            string  `json:"id"`
	ResidentBytes int64   `json:"resident_bytes"`
	Pinned        bool    `json:"pinned"`
	Loading       bool    `json:"loading"`
	LoadingForSec float64 `json:"loading_for_sec"`
	Active        int     `json:"active"`
	Waiting       int     `json:"waiting"`
	Prefilling    int     `json:"prefilling"`
	Generating    int     `json:"generating"`
	IdleSeconds   float64 `json:"idle_seconds"` // -1 = the engine did not say
	LiveTPS       float64 `json:"live_tps"`     // of the requests generating now, together; -1 = not reported
	PrefillPct    int     `json:"prefill_pct"`  // of the prompts being read, together; -1 = not reported
	Splash        bool    `json:"splash,omitempty"`
	Alias         string  `json:"alias,omitempty"` // the name clients see instead of ID; "" = ID itself
	// Listed is set for a model the engine lists in /v1/models without
	// saying what it is doing (OpenAI-compatible engines).
	Listed bool `json:"listed,omitempty"`
}

// Doing is what the model is doing now, "" when that is not known.
func (m LoadedModel) Doing() string {
	switch {
	case m.Loading:
		return "loading"
	case m.Prefilling > 0:
		return "prefilling"
	case m.Generating > 0:
		return "generating"
	case m.Active > 0:
		return "active"
	case m.IdleSeconds < 0:
		return ""
	}
	return "idle"
}

// Overview is one engine's live state, as the Engines page shows it: an
// oMLX engine's from Snapshot, any other OpenAI-compatible one's from
// CompatSnapshot (Kind says which).
// A section whose endpoint failed is left zero and explained in Errors
// (keys: "status", "activity", "models", "device"); one failure never
// blanks the rest.
type Overview struct {
	EngineID      int       `json:"engine_id"`
	EngineName    string    `json:"engine_name"`
	Kind          string    `json:"kind"`             // KindOMLX, KindImage or KindOpenAICompat
	Server        string    `json:"server,omitempty"` // the server software, when recognised ("MTPLX")
	FetchedAt     time.Time `json:"fetched_at"`
	State         State     `json:"state"`
	Version       string    `json:"version"`
	UptimeSeconds float64   `json:"uptime_seconds"`

	TotalRequests int64   `json:"total_requests"` // completed since the server started; 0 when unread
	Active        int     `json:"active"`
	Waiting       int     `json:"waiting"`
	GenTPS        float64 `json:"gen_tps"`     // average since server start
	PrefillTPS    float64 `json:"prefill_tps"` // average since server start
	CachePct      float64 `json:"cache_pct"`   // 0-100, average since server start
	// RatesKnown is set when the engine reported the three figures above.
	// oMLX averages them since it started; an OpenAI-compatible engine
	// over its recent requests (Turns.Count).
	RatesKnown bool `json:"rates_known"`

	MemUsed         int64    `json:"mem_used"`
	MemCeiling      int64    `json:"mem_ceiling"`
	PressureEnabled bool     `json:"pressure_enabled"`
	SoftBytes       int64    `json:"soft_bytes"`
	HardBytes       int64    `json:"hard_bytes"`
	PressureLevel   string   `json:"pressure_level"`
	Mem             MemState `json:"mem"`
	// LoadSecPerGiB is how long oMLX took to load a GiB so far; 0 = unknown.
	LoadSecPerGiB float64 `json:"load_sec_per_gib"`

	// Stale is set on a down engine's overview when the sections hold the
	// last values read while it was running, from LastOKAt (see Cache).
	Stale    bool      `json:"stale,omitempty"`
	LastOKAt time.Time `json:"last_ok_at,omitzero"`

	Turns *TurnStats `json:"turns,omitempty"` // OpenAI-compatible engines that report requests
	Image *ImageInfo `json:"image,omitempty"` // mfluxible's /health

	Models []LoadedModel     `json:"models"`
	Splash *Splash           `json:"splash,omitempty"` // only while it serves a model
	Device *DeviceInfo       `json:"device"`
	Checks []Check           `json:"checks"`
	Errors map[string]string `json:"errors,omitempty"`
}

// fetchTimeout bounds each endpoint call, so one slow route costs at most
// this long and the others still report.
const fetchTimeout = 2 * time.Second

const notAvailable = "Not available on this oMLX version"

// call is one endpoint's outcome.
type call struct {
	status  int
	latency time.Duration
	err     error
}

func (c call) check(path string) Check {
	ch := Check{Path: path, Status: c.status, LatencyMS: c.latency.Milliseconds(), OK: c.err == nil}
	if c.err != nil {
		ch.Err = c.err.Error()
	}
	return ch
}

// rejected reports a 401/403 from oMLX: the key, not the server, is wrong.
func (c call) rejected() bool {
	return c.status == http.StatusUnauthorized || c.status == http.StatusForbidden
}

// message is the text shown for a failed section.
func (c call) message() string {
	if c.status == http.StatusNotFound {
		return notAvailable
	}
	if errors.Is(c.err, context.DeadlineExceeded) {
		return "timed out"
	}
	return c.err.Error()
}

func fetch(ctx context.Context, a *engine.OpenAICompatAdapter, path string, out any) call {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	t0 := time.Now()
	var err error
	status := http.StatusOK
	if out == nil {
		// A liveness probe: only the status code matters.
		var resp *http.Response
		resp, err = engine.OMLXRequest(ctx, a, http.MethodGet, path, nil)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			status = resp.StatusCode
			if status < 200 || status >= 300 {
				err = &engine.UpstreamStatusError{Status: status}
			}
		} else {
			status = 0
		}
	} else if err = engine.OMLXJSON(ctx, a, http.MethodGet, path, nil, out); err != nil {
		status = 0
		var use *engine.UpstreamStatusError
		if errors.As(err, &use) {
			status = use.Status
		}
	}
	return call{status: status, latency: time.Since(t0), err: err}
}

// Snapshot reads an oMLX engine's live state. The six calls run at once,
// each bounded by fetchTimeout, so it returns within about that long even
// when a route hangs. Only while Splash serves a model does a seventh follow.
func Snapshot(ctx context.Context, id int, name string, a *engine.OpenAICompatAdapter) Overview {
	var (
		st       RuntimeStatus
		act      Activity
		ms       ModelsStatus
		dev      DeviceInfo
		calls    = map[string]call{}
		mu       sync.Mutex
		wg       sync.WaitGroup
		requests = []struct {
			key, path string
			out       any
		}{
			{"health", "/health", nil},
			{"v1models", "/v1/models", nil},
			{"status", "/api/status", &st},
			{"activity", "/admin/api/activity", &act},
			{"models", "/v1/models/status", &ms},
			{"device", "/admin/api/device-info", &dev},
		}
	)
	for _, r := range requests {
		wg.Go(func() {
			c := fetch(ctx, a, r.path, r.out)
			mu.Lock()
			calls[r.key] = c
			mu.Unlock()
		})
	}
	wg.Wait()

	o := Overview{EngineID: id, EngineName: name, Kind: KindOMLX, FetchedAt: time.Now(), Errors: map[string]string{}}
	o.Checks = []Check{
		calls["health"].check("/health"),
		calls["v1models"].check("/v1/models"),
		calls["status"].check("/api/status"),
		calls["activity"].check("/admin/api/activity"),
	}
	for _, k := range []string{"status", "activity", "models", "device"} {
		if c := calls[k]; c.err != nil {
			o.Errors[k] = c.message()
		}
	}

	switch {
	case calls["health"].err != nil:
		o.State = StateDown
		if _, ok := o.Errors["status"]; !ok {
			o.Errors["status"] = calls["health"].message()
		}
	case calls["status"].rejected() || calls["activity"].rejected() || calls["models"].rejected():
		o.State = StateAuth
	default:
		o.State = StateRunning
	}

	if calls["status"].err == nil {
		o.RatesKnown = true
		o.Version, o.UptimeSeconds = st.Version, st.UptimeSeconds
		o.Active, o.Waiting = st.ActiveRequests, st.WaitingRequests
		o.TotalRequests = int64(st.TotalRequests)
		o.GenTPS, o.PrefillTPS, o.CachePct = st.AvgGenerationTPS, st.AvgPrefillTPS, st.CacheEfficiency
		o.MemUsed, o.MemCeiling = st.ModelMemoryUsed, st.ModelMemoryMax
	}

	pool := act.ActiveModels
	activity := map[string]ActivityModel{}
	if calls["activity"].err == nil {
		if pool.ModelMemoryUsed > 0 {
			o.MemUsed = pool.ModelMemoryUsed
		}
		if o.MemCeiling == 0 {
			o.MemCeiling = pool.ModelMemoryMax
		}
		p := pool.MemoryPressure
		o.PressureEnabled, o.SoftBytes, o.HardBytes, o.PressureLevel = p.Enabled, p.SoftBytes, p.HardBytes, p.PressureLevel
		for _, m := range pool.Models {
			activity[m.ID] = m
		}
	}

	if calls["models"].err == nil {
		if ms.FinalCeiling > 0 {
			o.MemCeiling = ms.FinalCeiling
		}
		o.LoadSecPerGiB = ms.LoadSecondsPerGb // oMLX's "GB" is 2^30 bytes
		now := float64(time.Now().UnixNano()) / 1e9
		for _, m := range ms.Models {
			if !m.Loaded && !m.IsLoading || m.SourceModelID != "" {
				continue
			}
			lm := LoadedModel{ID: m.ID, Alias: m.ModelAlias, ResidentBytes: residentSize(m), Pinned: m.Pinned, Loading: m.IsLoading,
				Splash: m.ExternalEngine == "splash", IdleSeconds: -1, LiveTPS: -1, PrefillPct: -1}
			if m.IsLoading && m.LoadingStartedAt != nil {
				lm.LoadingForSec = now - *m.LoadingStartedAt
			}
			if am, ok := activity[m.ID]; ok {
				lm.Active, lm.Waiting, lm.IdleSeconds = am.ActiveRequests, am.WaitingRequests, am.IdleSeconds
				lm.Prefilling, lm.Generating = len(am.Prefilling), len(am.Generating)
				lm.LiveTPS, lm.PrefillPct = liveTPS(am.Generating), prefillPct(am.Prefilling)
			}
			o.Models = append(o.Models, lm)
		}
		sort.SliceStable(o.Models, func(i, j int) bool { return o.Models[i].ResidentBytes > o.Models[j].ResidentBytes })
	}

	if slices.ContainsFunc(o.Models, func(m LoadedModel) bool { return m.Splash }) {
		o.Splash, _ = GetSplash(ctx, a) // an extra: without it the rest still stands
	}

	if calls["device"].err == nil {
		d := dev
		o.Device = &d
	}

	o.Mem = MemStateFor(o.MemUsed, o.MemCeiling, o.SoftBytes, o.HardBytes, o.PressureEnabled)
	if len(o.Errors) == 0 {
		o.Errors = nil
	}
	return o
}

// liveTPS is the speed of the requests generating now, together; -1 when no
// row gives one.
func liveTPS(rows []GenerationRow) float64 {
	sum, known := 0.0, false
	for _, r := range rows {
		if r.TokensPerSecond != nil {
			sum, known = sum+*r.TokensPerSecond, true
		}
	}
	if !known {
		return -1
	}
	return sum
}

// prefillPct is how far the prompts being read are, together; -1 when no row
// says.
func prefillPct(rows []PrefillRow) int {
	var done, total float64
	for _, r := range rows {
		if r.Processed != nil && r.Total != nil {
			done, total = done+*r.Processed, total+*r.Total
		}
	}
	if total <= 0 {
		return -1
	}
	return int(min(done/total*100, 100))
}

// residentSize is the best size oMLX gives for a model in memory.
func residentSize(m ModelStatus) int64 {
	for _, n := range []int64{m.ActualSize, m.ResidentEstimated, m.EstimatedSize} {
		if n > 0 {
			return n
		}
	}
	return 0
}

// MemStateFor grades model memory use. It drives the memory bar's colour on
// the Engines page and the alert on the dashboard's oMLX tile.
//
// used is model memory in use; ceiling is the most oMLX will use for
// models (0 when unknown); soft and hard are oMLX's memory-pressure
// thresholds, meaningful only when pressureEnabled.
func MemStateFor(used, ceiling, soft, hard int64, pressureEnabled bool) MemState {
	// At or past the ceiling oMLX must evict, whatever the pressure settings.
	if ceiling > 0 && used >= ceiling {
		return MemHard
	}
	if pressureEnabled {
		switch {
		case hard > 0 && used >= hard:
			return MemHard
		case soft > 0 && used >= soft:
			return MemSoft
		}
		return MemOK
	}
	// No pressure guard: warn at 90% of the ceiling (used*10 >= ceiling*9
	// keeps it in integers).
	if ceiling > 0 && used*10 >= ceiling*9 {
		return MemSoft
	}
	return MemOK
}
