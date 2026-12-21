// Package reqlog collects the per-request facts the request log stores.
package reqlog

// Per-request detail collection for the request log.
//
// The request log used to record the envelope only — who, when, which path,
// which status. Answering "why was this answer slow / short / sent to the
// wrong engine" meant reading the slog lines beside the row, if they were
// still within retention at all. This file carries the facts the handlers
// already compute (engine chosen, tokens billed, stop reason, time to first
// token) from the moment they are known to the row that stores them.
//
// The mechanism is a context-injected collector: the request-log middleware (api.Server.RequestLog)
// creates one per request and reads it in its deferred insert, and handlers
// below fill it in place. No locks — the handler goroutine writes and the
// deferred read on that same goroutine reads after ServeHTTP returns.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"gateway42/internal/wire"
	"net/http"
	"time"
	"unicode/utf8"
)

// Detail is the mutable scratchpad one request's handlers write into.
// Every field is optional; zero values render as "—" in the UI.
type Detail struct {
	// id correlates the row with the X-Request-ID response header, so an
	// error a client shows on screen traces to exactly one audit row.
	ID string
	// start anchors latency and TTFT; set by the middleware at entry.
	Start time.Time

	// Routing: what the client asked for vs. what actually served it.
	// They differ when an engine reports an aliased/full tag name back.
	ModelRequested string
	ModelServed    string
	EngineName     string
	EngineType     string

	// Outcome, from the engine's own reporting.
	Streamed   bool
	StopReason string
	InTokens   int
	OutTokens  int

	// Performance. ttft is set once, on the first output reaching the client.
	TTFT time.Duration
	// duration is stamped by the middleware when ServeHTTP returns — not at
	// flush, which happens later on the writer goroutine and would otherwise
	// count queue wait as request time.
	Duration time.Duration

	// upstreamErr is the engine-side failure text for a 502/500, truncated
	// to MaxMsgLen — the reason a row says "Could not reach engine".
	UpstreamErr string
	// outcome marks an abnormal end the status code cannot show: a 200 whose
	// stream was interrupted or abandoned mid-flight.
	Outcome string

	UserAgent string
}

type detailKey struct{}

// New builds the collector for one request and returns it with
// the request already carrying it.
func New(r *http.Request) (*Detail, *http.Request) {
	d := &Detail{
		ID:    newRequestID(),
		Start: time.Now(),
		// Bounded by a fixed cap rather than cfg.MaxMsgLen: the header is
		// already limited by the server's per-line read cap, a UA longer
		// than this is noise, and MaxMsgLen is 0 until config loads.
		UserAgent: TruncateTo(r.Header.Get("User-Agent"), 512),
	}
	return d, r.WithContext(context.WithValue(r.Context(), detailKey{}, d))
}

// TruncateTo cuts s to n bytes on a rune boundary.
func TruncateTo(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// FromContext returns the collector, or nil when the request did not
// pass through the request-log middleware (api.Server.RequestLog) (direct handler calls in tests).
// Every setter below is nil-safe for exactly that reason.
func FromContext(r *http.Request) *Detail {
	d, _ := r.Context().Value(detailKey{}).(*Detail)
	return d
}

// maxModelLen caps a stored model name: until an engine is found to hold it,
// it is whatever text the client sent.
const maxModelLen = 256

// SetRequested records the model a client asked for, before routing, so that
// a request no engine can serve still says what it wanted.
func (d *Detail) SetRequested(model string) {
	if d != nil {
		d.ModelRequested = TruncateTo(model, maxModelLen)
	}
}

func (d *Detail) SetRouted(engineName, engineType, modelRequested string) {
	if d == nil {
		return
	}
	d.EngineName, d.EngineType, d.ModelRequested = engineName, engineType, modelRequested
}

func (d *Detail) SetStreamed() {
	if d != nil {
		d.Streamed = true
	}
}

// ApplyMeta folds one stream frame's metadata into the collector. Later
// frames overwrite earlier ones, which is the intent: usage and finish
// arrive on the terminal chunk. The served model sticks once set.
func (d *Detail) ApplyMeta(meta ChunkMeta) {
	if d == nil {
		return
	}
	if meta.Model != "" {
		d.ModelServed = meta.Model
	}
	if meta.InTokens != 0 || meta.OutTokens != 0 {
		d.InTokens, d.OutTokens = meta.InTokens, meta.OutTokens
	}
	if meta.Finish != "" {
		d.StopReason = meta.Finish
	}
}

// SetFirstToken records time-to-first-token once; later calls are ignored.
// Call it for the first frame that carries output: engines open a stream
// before they have read the prompt, and tok/s is counted from here on.
func (d *Detail) SetFirstToken() {
	if d == nil || d.TTFT != 0 {
		return
	}
	d.TTFT = time.Since(d.Start)
}

func (d *Detail) SetUpstreamErr(err error) {
	if d == nil || err == nil {
		return
	}
	d.UpstreamErr = TruncateTo(err.Error(), 512)
}

// SetTokens records a request's token counts where no typed payload or
// stream metadata carries them (the pass-through endpoints).
func (d *Detail) SetTokens(in, out int) {
	if d != nil {
		d.InTokens, d.OutTokens = in, out
	}
}

func (d *Detail) SetOutcome(o string) {
	if d != nil {
		d.Outcome = o
	}
}

// newRequestID mints the correlation id, in the style of the message and
// tool-call ids in internal/api/anthropic.go.
func newRequestID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return "req_" + hex.EncodeToString(b)
}

// RecordCompletion fills the collector from a non-streaming completion.
// The payload is either a typed *wire.ChatCompletion or the engine's raw JSON
// map (relayed unmodified), so both shapes are read here rather than forcing
// a marshal round-trip.
func RecordCompletion(r *http.Request, payload interface{}) {
	d := FromContext(r)
	if d == nil {
		return
	}
	switch p := payload.(type) {
	case *wire.ChatCompletion:
		if p.Model != "" {
			d.ModelServed = p.Model
		}
		d.InTokens, d.OutTokens = p.Usage.PromptTokens, p.Usage.CompletionTokens
		for _, ch := range p.Choices {
			if ch.FinishReason != nil {
				d.StopReason = *ch.FinishReason
			}
		}
	case map[string]interface{}:
		if m, _ := p["model"].(string); m != "" {
			d.ModelServed = m
		}
		if u, ok := p["usage"].(map[string]interface{}); ok {
			d.InTokens, d.OutTokens = wire.ToInt(u["prompt_tokens"]), wire.ToInt(u["completion_tokens"])
		}
		if choices, ok := p["choices"].([]interface{}); ok {
			for _, ci := range choices {
				if ch, ok := ci.(map[string]interface{}); ok {
					if fr, _ := ch["finish_reason"].(string); fr != "" {
						d.StopReason = fr
					}
				}
			}
		}
	}
}

// ChunkMeta is what an adapter learns from one stream frame beyond its text:
// the fields the request log wants, extracted during the parse the adapter
// already performs. Handlers must not re-parse payloads to get these — that
// was removed once already for costing a second full parse of every token.
type ChunkMeta struct {
	AuditText string
	Output    bool // carries text, reasoning or a tool call
	Model     string
	Finish    string // OpenAI finish_reason, "" until the terminal chunk
	InTokens  int
	OutTokens int
}
