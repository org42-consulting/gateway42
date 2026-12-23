package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"gateway42/internal/metrics"
	"gateway42/internal/reqlog"
	"gateway42/internal/wire"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// sharedTransport pools idle TCP connections across all engine adapters.
// Streaming and non-streaming requests reuse this transport; per-call
// timeouts are applied via context.WithTimeout rather than client.Timeout.
//
// DialContext is not boilerplate: without it the zero-value dialer has no
// connect timeout, so an engine whose host accepts TCP slowly (or black-holes
// packets) could sit in dial forever — ResponseHeaderTimeout only starts
// counting once the connection exists. 10s is generous for a LAN peer and
// still well under the 30s response-header budget.
var sharedTransport = &http.Transport{
	MaxIdleConns:          200,
	MaxIdleConnsPerHost:   32,
	MaxConnsPerHost:       64,
	IdleConnTimeout:       90 * time.Second,
	TLSHandshakeTimeout:   10 * time.Second,
	ExpectContinueTimeout: 1 * time.Second,
	ResponseHeaderTimeout: 30 * time.Second,
	DialContext: (&net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext,
	// Upstream TLS engines get HTTP/2 multiplexing; plain HTTP is unaffected.
	ForceAttemptHTTP2: true,
}

// SharedClient has no Timeout — long-lived streaming responses must not
// be cut off arbitrarily. Use context.WithTimeout for per-call deadlines.
var SharedClient = &http.Client{Transport: sharedTransport}

// CompletionClient is for non-streaming engine calls (chat, embeddings, the
// non-streaming pass-through endpoints). It has no response-header timeout:
// an engine answering a non-streaming request sends its headers only when the
// whole answer is ready, so the shared 30s header limit would cut every
// completion longer than 30s — whatever GW42_UPSTREAM_TIMEOUT says. Those
// calls are bounded by UpstreamChatTimeout's context instead. Streams keep
// the header limit: an engine starts a stream at once.
var CompletionClient = &http.Client{Transport: completionTransport()}

func completionTransport() *http.Transport {
	t := sharedTransport.Clone()
	t.ResponseHeaderTimeout = 0
	return t
}

// ControlClient applies a 5s deadline at the client level. Use for short
// metadata calls (Status, ListModels, /v1/models on OpenAI-compat) where
// the entire roundtrip including body read must complete quickly.
var ControlClient = &http.Client{Transport: sharedTransport, Timeout: 5 * time.Second}

// UpstreamChatTimeout caps a single non-streaming completion. A non-streaming
// response sends nothing until it is finished, so elapsed time is the only
// progress signal there is and a total budget is the only bound that can catch
// a wedged engine. It is an upper bound, not a target; the request context is
// the primary deadline, so a client that hangs up releases the engine's
// concurrency slot immediately rather than holding it for the rest of this
// budget. Streaming completions are bounded by silence instead — see
// StreamDeadline — because there a long generation is not a stalled one.
//
// It is GW42_UPSTREAM_TIMEOUT seconds, default 600. The old fixed 120s was
// about 7k output tokens at local-model speeds, after the prefill of a long
// prompt — less than a legitimate answer to a large request needs.
func (reg *Registry) UpstreamChatTimeout() time.Duration {
	return timeoutFor(reg.timeoutSec)
}

// defaultUpstreamTimeout applies when GW42_UPSTREAM_TIMEOUT is unset or 0.
const defaultUpstreamTimeout = 600 * time.Second

func timeoutFor(sec int) time.Duration {
	if sec > 0 {
		return time.Duration(sec) * time.Second
	}
	return defaultUpstreamTimeout
}

// RouteAliasPrefix marks the routes the Claude Desktop 3P config exports: the
// app drops an entry whose name references no Anthropic model, so each local
// model is offered under a Claude-shaped route (RouteAliasName) that carries
// its tier. The app sends the route back on every request, so the routing
// index and the engine request resolve it to the local model with
// RouteAliasModel.
const RouteAliasPrefix = "gw42-"

// RouteAliasName returns the route a local model gets in a Claude Desktop
// config, given its Claude tier (sonnet, haiku, …).
func RouteAliasName(tier, name string) string {
	return RouteAliasPrefix + tier + "-" + name
}

// RouteAliasModel returns the local model a route names, or the name itself
// when it is not a route alias — the common case.
func RouteAliasModel(name string) string {
	parts := strings.SplitN(name, "-", 3)
	if len(parts) == 3 && parts[0] == strings.TrimSuffix(RouteAliasPrefix, "-") {
		return parts[2]
	}
	return name
}

// A stream is bounded by inactivity rather than by total duration. Measured on
// the local engine at ~58 generated tokens/s, 120s of wall clock is only ~6.9k
// output tokens, which a single agent completion legitimately exceeds; a wedged
// engine by contrast stops sending bytes. StreamIdle is the gap that marks a
// stream dead, and StreamMax is the backstop for an engine that dribbles bytes
// forever, since a stream holds a goroutine and one of the
// GW42_UPSTREAM_CONCURRENCY slots for as long as it lives.
//
// Vars, not consts, so tests can drive both bounds without waiting on them.
var (
	StreamIdle = 60 * time.Second
	StreamMax  = 30 * time.Minute
)

// ErrStreamIdle and ErrStreamDeadline name the two ways a stream deadline gives
// up. They exist so the audit record can tell "the gateway capped this" from
// "the transport failed" — a bare context.Canceled from a timer cannot.
var (
	ErrStreamIdle     = errors.New("stream idle timeout")
	ErrStreamDeadline = errors.New("stream duration limit")
)

// StreamDeadline bounds an in-flight stream by inactivity, with an overall
// ceiling. The caller touches it after every chunk read; the derived context
// cancels when the gap between touches exceeds idle, when max elapses from
// construction, or when parent is cancelled — a client hanging up, which is
// always the fastest possible release of the upstream slot.
//
// context.WithCancelCause is what keeps those three distinguishable: a plain
// Timer-driven cancel would reach every Recv as an undifferentiated
// context.Canceled, which is exactly the ambiguity that made the old
// whole-stream cap uninterpretable in the logs.
type StreamDeadline struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	timer  *time.Timer
	idle   time.Duration
	max    time.Time // zero when unbounded
}

func NewStreamDeadline(parent context.Context, idle, overall time.Duration) *StreamDeadline {
	ctx, cancel := context.WithCancelCause(parent)
	d := &StreamDeadline{ctx: ctx, cancel: cancel, idle: idle}
	if overall > 0 {
		d.max = time.Now().Add(overall)
	}
	d.timer = time.AfterFunc(d.until(), d.fired)
	// The adapters find touch in the context and call it for every byte the
	// engine sends, not only for frames the handler sees. Engines keep a
	// connection alive during a long prefill with SSE comments (oMLX sends
	// ": keep-alive" every 10s) that the frame parsers rightly skip; touching
	// only per frame read those as silence, so a prompt that took more than
	// StreamIdle to prefill — a long Claude Code / Cowork session on a local
	// model — was cut off before the first token.
	d.ctx = context.WithValue(ctx, streamActivityKey{}, d.Touch)
	return d
}

type streamActivityKey struct{}

// TouchOnRead wraps an upstream body so each read that returns data records
// progress on the StreamDeadline carried by ctx, if any. Reads happen on the
// goroutine that calls Recv, the same one that touches the deadline per frame.
func TouchOnRead(ctx context.Context, r io.Reader) io.Reader {
	touch, ok := ctx.Value(streamActivityKey{}).(func())
	if !ok {
		return r
	}
	return activityReader{r: r, touch: touch}
}

type activityReader struct {
	r     io.Reader
	touch func()
}

func (a activityReader) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if n > 0 {
		a.touch()
	}
	return n, err
}

// fired runs on the timer goroutine. It can only have been armed for the sooner
// of the two deadlines, so the elapsed one is decided by comparing against max.
func (d *StreamDeadline) fired() {
	if !d.max.IsZero() && !time.Now().Before(d.max) {
		d.cancel(ErrStreamDeadline)
		return
	}
	d.cancel(ErrStreamIdle)
}

// Touch records progress, re-arming the timer for the sooner of the idle gap
// and whatever is left of the overall ceiling.
func (d *StreamDeadline) Touch() { d.timer.Reset(d.until()) }

func (d *StreamDeadline) until() time.Duration {
	left := d.idle
	if !d.max.IsZero() {
		if until := time.Until(d.max); until < left {
			left = until
		}
	}
	if left < 0 {
		left = 0
	}
	return left
}

// Cause reports why the deadline fired, or nil if it has not. Cancellation from
// parent is deliberately not reported here — a client that hung up is not a
// timeout, and the caller already knows by reading r.Context().
func (d *StreamDeadline) Cause() error {
	switch cause := context.Cause(d.ctx); {
	case errors.Is(cause, ErrStreamIdle), errors.Is(cause, ErrStreamDeadline):
		return cause
	default:
		return nil
	}
}

// Stop disarms the timer. The cause of a cancel that already happened survives
// it, so a deferred stop does not erase the reason a stream was capped.
func (d *StreamDeadline) Stop() {
	d.timer.Stop()
	d.cancel(context.Canceled)
}

// maxStreamLineSize bounds a single SSE/JSONL line. The default bufio.Scanner
// 64 KiB cap silently drops larger lines, which can happen when a model emits
// a long token chunk or embedded base64.
const maxStreamLineSize = 4 << 20 // 4 MiB

// NewStreamScanner returns a bufio.Scanner sized for streaming line input.
func NewStreamScanner(r io.Reader) *bufio.Scanner {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 0, 64<<10), maxStreamLineSize)
	return s
}

// ── Engine cache ──────────────────────────────────────────────────────────────

type engineCache struct {
	engines  []Config
	adapters map[int]Engine // keyed by engine ID
}

// Reload rebuilds the cached engines+adapters from the DB.
// Call after any successful reg.Save() and once during startup.
func (reg *Registry) Reload() error {
	engines, err := reg.Load()
	if err != nil {
		// Empty cache is valid (no engines configured yet).
		reg.cache.Store(&engineCache{engines: nil, adapters: map[int]Engine{}})
		return err
	}
	adapters := make(map[int]Engine, len(engines))
	for _, e := range engines {
		if a, err := reg.NewEngine(e); err == nil {
			adapters[e.ID] = a
		}
	}
	reg.cache.Store(&engineCache{engines: engines, adapters: adapters})
	return nil
}

// Configs returns the current snapshot of engine configs, or nil.
func (reg *Registry) Configs() []Config {
	c := reg.cache.Load()
	if c == nil {
		return nil
	}
	return c.engines
}

// Adapter returns the cached adapter for an engine ID, or nil.
func (reg *Registry) Adapter(id int) Engine {
	c := reg.cache.Load()
	if c == nil {
		return nil
	}
	return c.adapters[id]
}

// AdaptersByType returns all cached adapters of the given type, in the
// same order as the engine list.
func (reg *Registry) AdaptersByType(t string) []Engine {
	c := reg.cache.Load()
	if c == nil {
		return nil
	}
	out := make([]Engine, 0, len(c.engines))
	for _, e := range c.engines {
		if e.Type == t {
			if a := c.adapters[e.ID]; a != nil {
				out = append(out, a)
			}
		}
	}
	return out
}

// Engine type constants.
//
// TypeOMLX is oMLX, the first-class engine: OpenAI-compatible on the wire,
// plus what the gateway uses beyond that — its model management (Hugging
// Face search and download, delete, load and unload; see omlx.go), backend
// MCP tools, exact token counts, and the inlining of image URLs it does not
// fetch itself. TypeOpenAICompat is any other OpenAI-compatible server
// (vLLM, LM Studio, llama.cpp, the OpenAI API). Both use OpenAICompatAdapter.
//
// Ollama was a third type with its own adapter and wire translation; it was
// replaced by oMLX. Engines saved with it are moved to TypeOpenAICompat on
// Ollama's OpenAI-compatible /v1 endpoint at startup (migration.go).
const (
	TypeOMLX         = "omlx"
	TypeOpenAICompat = "openai_compat"
)

// Config holds per-engine settings, stored as JSON in the settings table.
type Config struct {
	ID      int    `json:"id,omitempty"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	BaseURL string `json:"base_url"`
	Port    int    `json:"port,omitempty"`    // legacy (Ollama); read only by the migration
	APIKey  string `json:"api_key,omitempty"` // for openai_compat engines
}

// Engine is the interface all model engine adapters must implement.
type Engine interface {
	Type() string
	Name() string
	Status() (bool, error)                                                                // health check
	ListModels() ([]map[string]interface{}, error)                                        // list available models
	Chat(ctx context.Context, req map[string]interface{}) (map[string]interface{}, error) // non-streaming
	StreamChat(ctx context.Context, req map[string]interface{}) (ChatStream, error)       // streaming
	BaseURL() string                                                                      // the engine's scheme://host[:port]/path, for display

	// Upstream concurrency control. Acquire blocks until a slot is free OR
	// ctx fires; Release returns the slot. Always pair them with defer.
	TryAcquire(ctx context.Context) bool
	Release()
}

// ChatStream is a live streaming completion. Recv returns successive SSE data
// payloads — the bytes that belong after "data: " — already in OpenAI wire
// shape, the metadata the adapter extracted from that payload (audit text,
// served model, finish reason, token counts — see reqlog.ChunkMeta), and io.EOF once
// the upstream stream ends normally. Close must always be called, and releases
// the underlying response body.
//
// This replaces a ChatStream(w, r, …) method that took an http.ResponseWriter.
// Handing adapters the writer meant SSE framing, error payloads, flushing and
// audit logging were reimplemented per engine type, and the translation could
// not be exercised without standing up an httptest recorder and parsing the
// framing back off. With a reader the handler owns the wire format once and a
// test can drive an adapter's translator straight from a bytes.Reader.
//
// The metadata rides along for the same reason the payload is pre-shaped:
// the adapter has already parsed the chunk (passthroughStream reads it), so
// it can hand the handler its audit text
// and usage for free. Having the handler re-unmarshal every frame was a
// second full parse of every token of every completion, on the request path,
// to re-derive text that was in hand one frame earlier.
type ChatStream interface {
	Recv() (payload []byte, meta reqlog.ChunkMeta, err error)
	Close() error
}

// auditChunk is the subset of a chat.completion.chunk the gateway reads for
// its own records: audit text, the served model, the finish reason, and the
// usage block (which OpenAI sends only on the final chunk, if at all).
type auditChunk struct {
	Model   string `json:"model"`
	Choices []struct {
		FinishReason *string `json:"finish_reason"`
		Delta        struct {
			Content string `json:"content"`
			// Raw, so that a shape nobody expects costs nothing but itself.
			ReasoningContent json.RawMessage `json:"reasoning_content"`
			Reasoning        json.RawMessage `json:"reasoning"` // vLLM's name
			ToolCalls        []struct {
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
	} `json:"choices"`
	Usage *wire.Usage `json:"usage"`
}

// metaFromChunk extracts the request-log metadata from an upstream chunk that
// arrives as bytes (the passthrough path). A payload that is not a chunk — an
// error object, say — contributes nothing: the stream already relayed it.
func metaFromChunk(payload []byte) reqlog.ChunkMeta {
	var c auditChunk
	if json.Unmarshal(payload, &c) != nil {
		return reqlog.ChunkMeta{}
	}
	var b strings.Builder
	var meta reqlog.ChunkMeta
	meta.Model = c.Model
	if c.Usage != nil {
		meta.InTokens, meta.OutTokens = c.Usage.PromptTokens, c.Usage.CompletionTokens
	}
	for _, ch := range c.Choices {
		b.WriteString(ch.Delta.Content)
		meta.Output = meta.Output || ch.Delta.Content != "" || len(ch.Delta.ToolCalls) > 0 ||
			saysSomething(ch.Delta.ReasoningContent) || saysSomething(ch.Delta.Reasoning)
		for _, tc := range ch.Delta.ToolCalls {
			if tc.Function.Name != "" {
				b.WriteString("\n[tool_call " + tc.Function.Name + "] ")
			}
			b.WriteString(tc.Function.Arguments)
		}
		if ch.FinishReason != nil {
			meta.Finish = *ch.FinishReason
		}
	}
	meta.AuditText = b.String()
	return meta
}

// saysSomething: the field is there, and not null or empty.
func saysSomething(v json.RawMessage) bool {
	s := string(v)
	return s != "" && s != "null" && s != `""`
}

// passthroughStream forwards an upstream that already speaks OpenAI SSE. It
// unwraps the "data: " framing so the handler can re-apply it uniformly for
// both engine types. Non-data lines (SSE comments, "event:", "id:") are
// dropped: this gateway emits nothing but data frames, and upstream keepalive
// comments have no meaning once our own writes drive the flush cadence.
type passthroughStream struct {
	body    io.ReadCloser
	scanner *bufio.Scanner
	done    bool
}

func (s *passthroughStream) Recv() ([]byte, reqlog.ChunkMeta, error) {
	if s.done {
		return nil, reqlog.ChunkMeta{}, io.EOF
	}
	for s.scanner.Scan() {
		payload, ok := strings.CutPrefix(strings.TrimSpace(s.scanner.Text()), "data:")
		if !ok {
			continue
		}
		if payload = strings.TrimSpace(payload); payload == "" {
			continue
		}
		if payload == "[DONE]" {
			// Swallow the upstream terminator; the handler emits its own, so
			// a stream that ends without one still terminates correctly.
			s.done = true
			return nil, reqlog.ChunkMeta{}, io.EOF
		}
		// One parse serves the audit text, the served model and the usage
		// block; the bytes go to the client unmodified either way.
		return []byte(payload), metaFromChunk([]byte(payload)), nil
	}
	if err := s.scanner.Err(); err != nil {
		return nil, reqlog.ChunkMeta{}, err
	}
	return nil, reqlog.ChunkMeta{}, io.EOF
}

func (s *passthroughStream) Close() error { return s.body.Close() }

// NewSSEStream wraps a response body that already speaks OpenAI SSE as a
// ChatStream. Close closes body. StreamChat builds the same stream over a
// live upstream; this is the constructor for a body obtained some other way.
func NewSSEStream(body io.ReadCloser) ChatStream {
	return &passthroughStream{body: body, scanner: NewStreamScanner(body)}
}

// Limiter caps simultaneous in-flight upstream requests per engine.
// One local engine cannot serve many parallel streams without thrashing; the
// cap returns 503 instead of letting the GPU run out of memory.
type Limiter struct {
	sem chan struct{}
}

// NewLimiter returns a Limiter with n slots; n <= 0 means the default, 8.
func NewLimiter(n int) *Limiter {
	if n <= 0 {
		n = 8
	}
	return &Limiter{sem: make(chan struct{}, n)}
}

func (c *Limiter) TryAcquire(ctx context.Context) bool {
	select {
	case c.sem <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (c *Limiter) Release() {
	select {
	case <-c.sem:
	default:
	}
}

// ── Engine CRUD ───────────────────────────────────────────────────────────────

// Load returns all configured engines from the DB.
//
// No row yet is the first-run state and comes back as an empty list, not an
// error. Any other error must reach the caller: every engine edit is a
// read-modify-write of this one value, so treating a failed read as "no
// engines" and saving the result replaces the whole list.
func (reg *Registry) Load() ([]Config, error) {
	val, ok, err := reg.settings.Setting("engines")
	if err != nil {
		return nil, err
	}
	if !ok || val == "" {
		return nil, nil
	}
	var engines []Config
	if err := json.Unmarshal([]byte(val), &engines); err != nil {
		return nil, err
	}
	return engines, nil
}

// Save persists the engine list to the DB settings table and refreshes
// the in-memory engine/adapter cache so subsequent requests see the change.
func (reg *Registry) Save(engines []Config) error {
	b, err := json.Marshal(engines)
	if err != nil {
		return err
	}
	if err := reg.settings.SetSetting("engines", string(b)); err != nil {
		return err
	}
	if err := reg.Reload(); err != nil {
		return err
	}
	// After the reload, not before: the async warm reads the adapter cache, so
	// a new engine must be in it by the time the warm lists engines. On a
	// failed reload the in-memory set is unchanged, and leaving its probe data
	// cached is exactly right.
	reg.Changed()
	return nil
}

// NewEngine creates an Engine implementation from a config.
func (reg *Registry) NewEngine(cf Config) (Engine, error) {
	switch cf.Type {
	case TypeOMLX, TypeMfluxible, TypeOpenAICompat:
		a := NewAdapter(cf, reg.concurrency)
		a.timeout = reg.UpstreamChatTimeout()
		return a, nil
	default:
		return nil, fmt.Errorf("unknown engine type: %s", cf.Type)
	}
}

// ModelName extracts the model identifier from a model listing entry: "id"
// in OpenAI's shape, with "name" as a fallback for servers that use it.
func ModelName(m map[string]interface{}) string {
	if n, _ := m["id"].(string); n != "" {
		return n
	}
	n, _ := m["name"].(string)
	return n
}

// ContextWindow reads a model's context window, in tokens, from an engine's
// raw model entry: the first positive value among the field names engines
// use for it (oMLX, vLLM, LM Studio and others differ). 0 means unknown.
func ContextWindow(m map[string]interface{}) int {
	for _, key := range []string{"max_input_tokens", "max_model_len", "max_context_length", "context_length", "context_window"} {
		if n := wire.ToInt(m[key]); n > 0 {
			return n
		}
	}
	return 0
}

// ModelDetail is one model as the admin console lists it.
type ModelDetail struct {
	Name string
	Size string
	// oMLX models: Manageable when the engine is oMLX (load, unload, delete
	// apply), Loaded / Loading from its /v1/models/status. Downloads is a
	// Hugging Face search result's download count.
	Manageable bool
	Loaded     bool
	Loading    bool
	Downloads  int
}

// ── Probe cache ───────────────────────────────────────────────────────────────

const probeCacheTTL = 10 * time.Second

// ProbeData is everything one probe of an engine yields. raw keeps the
// unmodified ListModels payload so /v1/models can report per-model metadata
// (created, size, owner) without a second round of upstream calls — the probe
// already fetched it.
type ProbeData struct {
	Status  bool
	Models  []string
	Details []ModelDetail
	Raw     []map[string]interface{}
}

type probeEntry struct {
	ProbeData
	expiry time.Time

	// inflight is non-nil while a refresh is running for this engine and is
	// closed when that refresh finishes. Callers that find it set wait on it
	// instead of starting a second upstream probe.
	inflight chan struct{}
}

// Probe returns probe data for the given engine ID, refreshing
// from upstream only if the cache is stale.
//
// Concurrent callers for the same engine collapse onto a single upstream
// probe: the first caller owns the refresh and the rest block on its
// completion channel. Without that, one cold cache entry plus a burst of
// dashboard loads would open one connection per request to an engine that
// is, by definition, already slow to answer.
func (reg *Registry) Probe(id int, e Engine) ProbeData {
	for {
		reg.probeMu.Lock()
		entry, ok := reg.probes[id]
		if ok && entry.inflight != nil {
			// Someone else is already refreshing — wait, then re-read.
			wait := entry.inflight
			reg.probeMu.Unlock()
			<-wait
			continue
		}
		if ok && time.Now().Before(entry.expiry) {
			reg.probeMu.Unlock()
			return entry.ProbeData
		}
		// We own the refresh. Publish the in-flight marker, preserving any
		// stale values already in the entry.
		done := make(chan struct{})
		entry.inflight = done
		reg.probes[id] = entry
		gen := reg.probeGen
		reg.probeMu.Unlock()
		return reg.refreshProbe(id, e, done, gen)
	}
}

// refreshProbe probes upstream, stores the result, and releases callers
// blocked on done. If the probe panics it clears the entry rather than
// leaving an in-flight marker behind a closed channel, which would spin
// waiters forever.
//
// gen is reg.probeGen as it was when the refresh was published. If the cache has
// been invalidated since, the in-flight marker went with the old map: the
// result is returned to this caller but not stored, and nothing is deleted,
// since any entry now under id belongs to a newer refresh.
func (reg *Registry) refreshProbe(id int, e Engine, done chan struct{}, gen uint64) ProbeData {
	finished := false
	defer func() {
		if !finished {
			reg.probeMu.Lock()
			if reg.probeGen == gen {
				delete(reg.probes, id)
			}
			reg.probeMu.Unlock()
		}
		close(done)
	}()

	data := probeEngineFull(e)

	// oMLX probes also ask which models are loaded and which are helpers:
	// one /v1/models/status call per probe, bounded so a slow oMLX answer
	// only costs this refresh its overlay, not the whole probe.
	if a, ok := e.(*OpenAICompatAdapter); ok && IsOMLX(a) {
		ovCtx, cancel := context.WithTimeout(context.Background(), ownIDsTimeout)
		defer cancel()
		data = omlxStatusOverlay(ovCtx, a, data)
	}

	reg.probeMu.Lock()
	if reg.probeGen == gen {
		reg.probes[id] = probeEntry{
			ProbeData: data,
			expiry:    time.Now().Add(probeCacheTTL),
		}
	}
	finished = true
	reg.probeMu.Unlock()
	return data
}

// invalidateProbes clears the probe cache. Call after engine edits so
// the admin sees fresh data immediately.
func (reg *Registry) invalidateProbes() {
	reg.probeMu.Lock()
	reg.probes = map[int]probeEntry{}
	reg.probeGen++
	reg.probeMu.Unlock()
	// The routing index is derived from probe data, so it is stale the moment
	// the probes are. Dropping it here is what makes a freshly pulled model
	// routable immediately instead of up to routeIndexTTL later.
	reg.InvalidateRoutes()
}

// WarmProbes runs probes for all engines in parallel, returning when
// every probe finishes or ctx fires, whichever is first. Stale entries are
// refreshed; fresh ones are skipped.
func (reg *Registry) WarmProbes(ctx context.Context) {
	engines := reg.Configs()
	if len(engines) == 0 {
		return
	}
	done := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		for _, e := range engines {
			a := reg.Adapter(e.ID)
			if a == nil {
				continue
			}
			wg.Add(1)
			go func(id int, ad Engine) {
				defer wg.Done()
				reg.Probe(id, ad)
			}(e.ID, a)
		}
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		// Goroutines keep running; their results will populate the cache
		// for the next page load.
	}
}

// NavEngine is one row of the sidebar's engine box.
type NavEngine struct {
	ID    int
	Name  string
	State string // "online", "offline" or "unknown"
}

// NavEngines reports every configured engine's state from the probe cache
// without ever waiting on an upstream: the sidebar is on every admin page, and
// one dead engine must not slow them all down. When the cache has gaps it
// starts a background warm-up, so the next page load shows fresh states.
func (reg *Registry) NavEngines() []NavEngine {
	engines := reg.Configs()
	out := make([]NavEngine, 0, len(engines))
	refresh := false
	for _, e := range engines {
		state, stale := reg.peekProbeState(e.ID)
		refresh = refresh || stale
		out = append(out, NavEngine{ID: e.ID, Name: e.Name, State: state})
	}
	if refresh {
		go reg.WarmProbes(context.Background())
	}
	return out
}

// peekProbeData reads one engine's full probe data without probing. found is
// false when there is nothing to show: no entry at all, or the in-flight
// marker of a first probe that has not finished — its zero values would read
// as "down with no models" rather than "not yet known". stale marks data past
// its expiry; a refresh already in flight is not stale, since another warm
// would only queue behind it.
func (reg *Registry) peekProbeData(id int) (pd ProbeData, found, stale bool) {
	reg.probeMu.Lock()
	defer reg.probeMu.Unlock()
	entry, ok := reg.probes[id]
	if !ok {
		return ProbeData{}, false, true
	}
	if entry.expiry.IsZero() {
		return ProbeData{}, false, entry.inflight == nil
	}
	return entry.ProbeData, true, entry.inflight == nil && !time.Now().Before(entry.expiry)
}

// ProbeSnapshot returns probe data for every cached engine that has
// finished at least one probe, and whether any engine needs a refresh. It
// never waits on an upstream: the point is that a page renders from what the
// cache already holds — even expired data — while a refresh runs behind it,
// instead of paying for a probe round on the request path.
func (reg *Registry) ProbeSnapshot() (map[int]ProbeData, bool) {
	engines := reg.Configs()
	snap := make(map[int]ProbeData, len(engines))
	stale := false
	for _, e := range engines {
		pd, found, needsRefresh := reg.peekProbeData(e.ID)
		if found {
			snap[e.ID] = pd
		}
		stale = stale || needsRefresh
	}
	return snap, stale
}

// Changed is what every engine or model mutation calls: it drops the
// probe cache and the routing index derived from it, then immediately starts
// refilling both off the request path. Invalidation alone made the next reader
// pay — a cold route index is a synchronous rebuild, and a cold probe cache
// plus a peek-less reader is a blocking warm. Kicking the refill here means
// the next page load renders from the previous snapshot instead.
//
// The warm runs detached (no caller context): a pull handler returning must
// not cancel the refresh its own change just triggered.
func (reg *Registry) Changed() {
	reg.invalidateProbes()
	go reg.WarmProbes(context.Background())
	reg.RefreshRoutesAsync()
}

// peekProbeState reads one engine's state from the probe cache without
// probing. It returns the state to show ("online", "offline" or "unknown")
// and whether the cache needs a refresh for that engine.
//
// An expired entry still shows its last result: a state a few seconds old is
// more useful than "unknown", and the refresh it triggers replaces it. A
// refresh already in flight is not stale; starting another would only queue
// behind it.
func (reg *Registry) peekProbeState(id int) (state string, stale bool) {
	reg.probeMu.Lock()
	defer reg.probeMu.Unlock()
	entry, ok := reg.probes[id]
	if !ok {
		return "unknown", true
	}
	// A zero expiry means no probe has finished yet: the entry is the
	// in-flight marker of the first one, and its zero status is not "down".
	if entry.expiry.IsZero() {
		return "unknown", entry.inflight == nil
	}
	state = "offline"
	if entry.Status {
		state = "online"
	}
	return state, entry.inflight == nil && !time.Now().Before(entry.expiry)
}

// probeEngineFull probes an engine adapter for status, model names, and model details.
func probeEngineFull(e Engine) ProbeData {
	status, err := e.Status()
	if err != nil || !status {
		return ProbeData{}
	}
	models, err := e.ListModels()
	if err != nil {
		return ProbeData{Status: true}
	}
	var names []string
	var details []ModelDetail
	for _, m := range models {
		n := ModelName(m)
		if n == "" {
			continue
		}
		names = append(names, n)
		sizeB, _ := m["size"].(float64)
		var sizeStr string
		if sizeB >= 1_000_000_000 {
			sizeStr = fmt.Sprintf("%.1f GB", sizeB/1e9)
		} else if sizeB > 0 {
			sizeStr = fmt.Sprintf("%d MB", int(sizeB)/1_000_000)
		}
		details = append(details, ModelDetail{Name: n, Size: sizeStr})
	}
	return ProbeData{Status: true, Models: names, Details: details, Raw: models}
}

// filterModelNames drops the given names from a probe's model list, details,
// and raw entries alike, so every reader of the probe cache (catalogue,
// config exports, route index) sees the same set.
func filterModelNames(pd ProbeData, drop map[string]bool) ProbeData {
	if len(drop) == 0 {
		return pd
	}
	names := make([]string, 0, len(pd.Models))
	for _, n := range pd.Models {
		if !drop[n] {
			names = append(names, n)
		}
	}
	details := make([]ModelDetail, 0, len(pd.Details))
	for _, d := range pd.Details {
		if !drop[d.Name] {
			details = append(details, d)
		}
	}
	raw := make([]map[string]interface{}, 0, len(pd.Raw))
	for _, m := range pd.Raw {
		if !drop[ModelName(m)] {
			raw = append(raw, m)
		}
	}
	pd.Models, pd.Details, pd.Raw = names, details, raw
	return pd
}

// openUpstreamStream sends a streaming request and, once upstream has accepted
// it, returns the live response body. On success the caller owns the body and
// must Close it.
//
// It is timed as op="stream", and the timing deliberately stops here, at the
// response headers. The full stream lasts as long as the generation does, so
// timing that would measure output length rather than engine latency; the
// whole-request duration is already in gw42_http_request_duration_seconds.
func openUpstreamStream(engineType string, httpReq *http.Request) (io.ReadCloser, error) {
	start := time.Now()
	resp, err := SharedClient.Do(httpReq)
	if err != nil {
		metrics.RecordUpstream(engineType, "stream", start, err)
		return nil, err
	}
	if resp.StatusCode != 200 {
		// Not deferred because the success path hands this body to the stream
		// and must not close it. The close error is dropped on purpose: we are
		// already returning the failure the caller needs to see, and replacing
		// it with a close error would hide the status code.
		var err error = NewUpstreamStatusError(resp)
		_ = resp.Body.Close()
		metrics.RecordUpstream(engineType, "stream", start, err)
		return nil, err
	}
	metrics.RecordUpstream(engineType, "stream", start, nil)
	return resp.Body, nil
}

// ─────────────────── OpenAICompatAdapter ──────────────────────────────────────

type OpenAICompatAdapter struct {
	cfg Config
	*Limiter
	// timeout bounds a non-streaming Chat call; zero means the default (see
	// Registry.UpstreamChatTimeout).
	timeout time.Duration
}

// Type is TypeOMLX for an oMLX engine and TypeOpenAICompat otherwise.
func (a *OpenAICompatAdapter) Type() string {
	if a.cfg.Type == TypeOMLX {
		return TypeOMLX
	}
	return TypeOpenAICompat
}

// IsOMLX reports whether e is an oMLX engine.
func IsOMLX(e Engine) bool                  { return e != nil && e.Type() == TypeOMLX }
func (a *OpenAICompatAdapter) Name() string { return a.cfg.Name }

func (a *OpenAICompatAdapter) BaseURL() string {
	return strings.TrimRight(a.Upstream(""), "/")
}

// Upstream joins the engine's base URL with an API path such as
// "/v1/models".
//
// The base may be given with or without its /v1: OpenAI-compatible servers
// (oMLX, LM Studio, vLLM) and the OpenAI SDKs all document the base URL as
// "http://host:port/v1", while every path here already starts with /v1. A
// trailing /v1 is therefore dropped from the base, not the path, so a prefix
// in front of it (a proxy mount like /openai/v1) survives. Normalising here
// rather than when the form is saved also repairs engines stored that way.
func (a *OpenAICompatAdapter) Upstream(path string) string {
	u := strings.TrimSpace(a.cfg.BaseURL)
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		u = "http://" + u
	}
	u = strings.TrimSuffix(strings.TrimRight(u, "/"), "/v1")
	if path == "" || path == "/" {
		return u
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return u + path
}

func (a *OpenAICompatAdapter) doReq(method, path string, body io.Reader) (*http.Response, error) {
	r, err := http.NewRequest(method, a.Upstream(path), body)
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", "application/json")
	if a.cfg.APIKey != "" {
		r.Header.Set("Authorization", "Bearer "+a.cfg.APIKey)
	}
	return ControlClient.Do(r)
}

func (a *OpenAICompatAdapter) Status() (bool, error) {
	var up bool
	err := metrics.ObserveUpstream(a.Type(), "status", func() error {
		resp, err := a.doReq("GET", "/v1/models", nil)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		return statusErr(resp, &up)
	})
	return up, err
}

func (a *OpenAICompatAdapter) ListModels() ([]map[string]interface{}, error) {
	var result map[string]interface{}
	err := metrics.ObserveUpstream(a.Type(), "list_models", func() error {
		resp, err := a.doReq("GET", "/v1/models", nil)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return fmt.Errorf("engine returned %d", resp.StatusCode)
		}
		return json.NewDecoder(resp.Body).Decode(&result)
	})
	if err != nil {
		return nil, err
	}
	data, _ := result["data"].([]interface{})
	models := make([]map[string]interface{}, 0, len(data))
	for _, m := range data {
		if mm, ok := m.(map[string]interface{}); ok {
			models = append(models, mm)
		}
	}
	return models, nil
}

func (a *OpenAICompatAdapter) Chat(ctx context.Context, req map[string]interface{}) (map[string]interface{}, error) {
	body, _ := json.Marshal(req)
	ctx, cancel := context.WithTimeout(ctx, a.chatTimeout())
	defer cancel()

	var result map[string]interface{}
	err := metrics.ObserveUpstream(a.Type(), "chat", func() error {
		httpReq, _ := http.NewRequestWithContext(ctx, "POST", a.Upstream("/v1/chat/completions"), bytes.NewReader(body))
		httpReq.Header.Set("Content-Type", "application/json")
		if a.cfg.APIKey != "" {
			httpReq.Header.Set("Authorization", "Bearer "+a.cfg.APIKey)
		}
		resp, err := CompletionClient.Do(httpReq)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return NewUpstreamStatusError(resp)
		}
		return json.NewDecoder(resp.Body).Decode(&result)
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// StreamChat opens a streaming completion. The upstream already speaks OpenAI
// SSE, so no translation is needed — only unwrapping of the frames.
func (a *OpenAICompatAdapter) StreamChat(ctx context.Context, req map[string]interface{}) (ChatStream, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, "POST", a.Upstream("/v1/chat/completions"), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if a.cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+a.cfg.APIKey)
	}

	stream, err := openUpstreamStream(a.Type(), httpReq)
	if err != nil {
		return nil, err
	}
	return &passthroughStream{body: stream, scanner: NewStreamScanner(TouchOnRead(ctx, stream))}, nil
}

// statusErr turns a health-probe response into the Status result. A non-200
// is an error naming the status and the upstream's reason, not a bare
// "down": the engine was reached and refused, and only the status tells a
// wrong API key (401) from a wrong base URL (404).
func statusErr(resp *http.Response, up *bool) error {
	*up = resp.StatusCode == http.StatusOK
	if *up {
		return nil
	}
	return fmt.Errorf("engine returned %s%s", resp.Status, upstreamErrDetail(resp.Body))
}

// upstreamErrDetail reads a bounded excerpt of an error response body and
// formats it for appending to an error message, or returns "" when the body
// adds nothing the status has not already said.
//
// Bounded twice on purpose. These strings reach the admin through a flash, and
// flashes are serialised into the session *cookie*, so an engine that answers
// an error with a page of HTML would push the cookie past the ~4KB browsers
// accept — turning a readable error into a failed session save.
func upstreamErrDetail(body io.Reader) string {
	if msg := upstreamErrMessage(body); msg != "" {
		return ": " + msg
	}
	return ""
}

// upstreamErrMessage is upstreamErrDetail's reason without the ": " prefix:
// the engine's own error message, one line, at most 200 runes, or "".
func upstreamErrMessage(body io.Reader) string {
	raw, err := io.ReadAll(io.LimitReader(body, 2048))
	if err != nil || len(raw) == 0 {
		return ""
	}
	// Some servers put the reason in a JSON "error" string; OpenAI-compatible
	// engines nest it as error.message; FastAPI-based engines (vLLM's and
	// oMLX's bare HTTPExceptions) use a "detail" string. Anything that
	// matches none is shown as-is, so an unexpected upstream is still
	// diagnosable.
	var payload struct {
		Error  json.RawMessage `json:"error"`
		Detail json.RawMessage `json:"detail"`
	}
	msg := string(raw)
	if json.Unmarshal(raw, &payload) == nil {
		var flat string
		var nested struct {
			Message string `json:"message"`
		}
		switch {
		case len(payload.Error) > 0 && json.Unmarshal(payload.Error, &flat) == nil && flat != "":
			msg = flat
		case len(payload.Error) > 0 && json.Unmarshal(payload.Error, &nested) == nil && nested.Message != "":
			msg = nested.Message
		case len(payload.Detail) > 0 && json.Unmarshal(payload.Detail, &flat) == nil && flat != "":
			msg = flat
		}
	}
	// Collapse to a single line: this ends up in a one-line flash.
	msg = strings.Join(strings.Fields(msg), " ")
	if msg == "" {
		return ""
	}
	if r := []rune(msg); len(r) > 200 {
		msg = string(r[:200]) + "…"
	}
	return msg
}

// UpstreamStatusError is an engine that was reached and refused: a non-200
// answer to a completion request. It is kept distinct from a transport error
// because the two must reach the client differently. An engine that cannot
// be reached is the gateway's problem (502, retryable); an engine that
// rejects the request — the prompt exceeds its context window, a tool schema
// it cannot compile — is the client's, and only a 4xx with the engine's
// reason lets the client act on it (Claude Code compacts on "prompt is too
// long"; every SDK retries a 5xx, which would just send the same doomed
// request three times).
type UpstreamStatusError struct {
	Status  int
	Message string // the engine's reason, possibly ""
}

func (e *UpstreamStatusError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("engine returned %d", e.Status)
	}
	return fmt.Sprintf("engine returned %d: %s", e.Status, e.Message)
}

// NewUpstreamStatusError reads the reason from a non-200 response. The caller
// still owns and closes the body.
func NewUpstreamStatusError(resp *http.Response) *UpstreamStatusError {
	return &UpstreamStatusError{Status: resp.StatusCode, Message: upstreamErrMessage(resp.Body)}
}

// Context is the deadline's derived context: pass it to the upstream call. It
// is cancelled with the cause Cause reports.
func (d *StreamDeadline) Context() context.Context { return d.ctx }

// Embed asks the engine for embeddings (POST /v1/embeddings).
func (a *OpenAICompatAdapter) Embed(ctx context.Context, req map[string]interface{}) (map[string]interface{}, error) {
	return a.PostJSON(ctx, "embed", "/v1/embeddings", req)
}

// PostJSON sends one bounded JSON request to the engine's path and decodes
// the JSON answer; a non-200 is an UpstreamStatusError, as for completions.
// op labels the upstream metrics. The call is bounded by the same timeout as
// a non-streaming Chat.
func (a *OpenAICompatAdapter) PostJSON(ctx context.Context, op, path string, req map[string]interface{}) (map[string]interface{}, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, a.chatTimeout())
	defer cancel()

	var result map[string]interface{}
	err = metrics.ObserveUpstream(a.Type(), op, func() error {
		httpReq, err := http.NewRequestWithContext(ctx, "POST", a.Upstream(path), bytes.NewReader(body))
		if err != nil {
			return err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		if a.cfg.APIKey != "" {
			httpReq.Header.Set("Authorization", "Bearer "+a.cfg.APIKey)
		}
		resp, err := CompletionClient.Do(httpReq)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return NewUpstreamStatusError(resp)
		}
		return json.NewDecoder(resp.Body).Decode(&result)
	})
	return result, err
}

// chatTimeout bounds one non-streaming call to the engine.
func (a *OpenAICompatAdapter) chatTimeout() time.Duration {
	if a.timeout > 0 {
		return a.timeout
	}
	return defaultUpstreamTimeout
}
