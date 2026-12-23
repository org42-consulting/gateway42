package api

// HTTP handlers for the OpenAI-compatible /v1 surface, plus the two unauthenticated
// endpoints that exist for the same audience (CORS preflight and health).
//
// The admin web UI lives in internal/web. The two surfaces have almost nothing
// in common: this one is bearer-authenticated, returns JSON and SSE, and is
// consumed by OpenAI SDK clients; the other is cookie-authenticated, returns
// HTML, and is consumed by a browser. Keeping them in separate packages means a
// change to the admin panel cannot accidentally alter the API contract, and the
// /v1 contract can be read end to end.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"gateway42/internal/auth"
	"gateway42/internal/config"
	"gateway42/internal/engine"
	"gateway42/internal/httpx"
	"gateway42/internal/metrics"
	"gateway42/internal/reqlog"
	"gateway42/internal/wire"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// ─────────────────────────────── CORS preflight ────────────────────────────────

// HandleCorsPreflight handles CORS preflight requests
func HandleCorsPreflight(w http.ResponseWriter, r *http.Request) {
	for k, v := range corsHeaders {
		w.Header().Set(k, v)
	}
	w.WriteHeader(http.StatusNoContent)
}

// ─────────────────────────────── Health ───────────────────────────────────────

// HandleHealth returns a simple health check response
func HandleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"status":"ok"}`))
}

// ─────────────────────────────── API: models ──────────────────────────────────

func (srv *Server) handleListModels(w http.ResponseWriter, r *http.Request) {
	// Auth already resolved by Auth; if user is nil here, the
	// middleware was bypassed (programming error).
	if userFromContext(r) == nil {
		httpx.JSON(w, 401, openaiError("Invalid API key", "authentication_error"))
		return
	}

	engines := srv.engines.Configs()
	if len(engines) == 0 {
		httpx.JSON(w, 502, openaiError("No engines configured", "api_error"))
		return
	}

	// Aggregate across every engine, not just the first. Reading from the
	// probe cache means this costs no upstream calls in the common case, and
	// an engine that is down contributes nothing instead of failing the whole
	// listing — a partial catalogue is more useful than a 502.
	//
	// Peek first, warm only when empty: the old warm-then-read blocked every
	// client on the slowest engine for up to the warm budget, and then on any
	// probe that had started earlier with no deadline of its own. Expired
	// cache data still answers here; the refresh runs behind the response.
	snap, stale := srv.engines.ProbeSnapshot()
	if len(snap) == 0 {
		// Nothing cached at all (cold start): pay one bounded wait so the
		// first client after a restart gets a catalogue rather than a 502.
		warmCtx, warmCancel := context.WithTimeout(r.Context(), 5*time.Second)
		srv.engines.WarmProbes(warmCtx)
		warmCancel()
		snap, stale = srv.engines.ProbeSnapshot()
	}
	if stale {
		go srv.engines.WarmProbes(context.Background())
	}

	modelList := make([]wire.Model, 0, 16)
	seen := make(map[string]bool)
	reachable := 0

	for _, e := range engines {
		pd, ok := snap[e.ID]
		if !ok || !pd.Status {
			continue
		}
		reachable++
		for _, m := range pd.Raw {
			name := engine.ModelName(m)
			if name == "" || seen[name] {
				// Same model on two engines is one entry in the catalogue;
				// engineReg.SelectEngine decides which host serves it.
				continue
			}
			seen[name] = true

			// OpenAI-compatible engines send a numeric "created". Fall back to
			// now rather than 0, which some clients render as 1970.
			created, _ := m["created"].(float64)
			if created == 0 {
				created = float64(time.Now().Unix())
			}
			modelList = append(modelList, wire.Model{
				ID:      name,
				Object:  "model",
				Created: int64(created),
				// The engine that actually holds this model, not a blanket
				// value taken from engines[0].
				OwnedBy:     e.Type,
				Type:        "model",
				DisplayName: name,
				CreatedAt:   time.Unix(int64(created), 0).UTC().Format(time.RFC3339),
				Size:        int64(wire.ToInt(m["size"])),

				MaxInputTokens:      modelContextWindow(m),
				AnthropicFamilyTier: stringField(m, "anthropic_family_tier"),
				IsFamilyDefault:     m["is_family_default"] == true,
			})
		}
	}

	if reachable == 0 {
		slog.Error("v1/models: no engine reachable", "configured", len(engines))
		httpx.JSON(w, 502, openaiError("Could not reach any engine", "api_error"))
		return
	}

	list := wire.ModelList{Object: "list", Data: modelList}
	if len(modelList) > 0 {
		list.FirstID = &modelList[0].ID
		list.LastID = &modelList[len(modelList)-1].ID
	}
	httpx.JSON(w, 200, list)
}

// ─────────────────────────────── API: whoami ─────────────────────────────────

// whoamiResponse is the body of GET /v1/whoami. A typed struct rather than a
// map so the wire shape is declared next to the handler that emits it.
type whoamiResponse struct {
	Name         string `json:"name"`
	Status       string `json:"status"`
	RateLimitRPM int    `json:"rate_limit_rpm"`
	KeyCreatedAt string `json:"key_created_at"`
}

// handleWhoami reports the identity the caller authenticated as. It is the
// programmatic counterpart of the admin panel's user list: a client that
// wants to confirm which key it is presenting — and that its key is active —
// can ask without reaching the admin UI. The auth middleware has already
// validated the key; a nil user here means the middleware was bypassed (a
// programming error), like the other /v1 handlers. It is a /v1/ route, so
// RateLimit covers it like the rest.
func handleWhoami(w http.ResponseWriter, r *http.Request) {
	user := userFromContext(r)
	if user == nil {
		httpx.JSON(w, 401, openaiError("Invalid API key", "authentication_error"))
		return
	}
	httpx.JSON(w, 200, whoamiResponse{
		Name:         user.Name,
		Status:       user.Status,
		RateLimitRPM: user.RateLimit,
		KeyCreatedAt: user.CreatedAt,
	})
}

// ─────────────────────────────── API: chat completions ────────────────────────

func (srv *Server) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	user := userFromContext(r)
	if user == nil {
		httpx.JSON(w, 401, openaiError("Invalid API key", "authentication_error"))
		return
	}

	// The per-minute rate limit is enforced by RateLimit upstream
	// of this handler, so there is no inline check left here — one token is
	// consumed per request, not one per layer.

	// The daily token quota gates total consumption rather than speed, and
	// CheckQuota fails open on any error (a DB hiccup must not block all
	// traffic), so it is safe on the request path. It sits with the other
	// admission checks, before the body is read: an over-quota client costs
	// no parsing.
	if q := srv.store.CheckQuota(user.Name); q.Exceeded() {
		httpx.JSON(w, 429, openaiError("Daily token quota exceeded", "rate_limit_error"))
		return
	}
	data, ok := srv.decodeAPIBody(w, r, writeOpenAIError)
	if !ok {
		return
	}
	if _, ok := data["messages"]; !ok {
		httpx.JSON(w, 400, openaiError("'messages' is required", "invalid_request_error"))
		return
	}

	rawMsgs, _ := data["messages"].([]interface{})
	messages := srv.sanitizeMessages(rawMsgs)
	model, _ := data["model"].(string)

	// Failover routing: engineReg.RouteModel returns every engine that holds the
	// model, primary first, and each engine's TryAcquire takes a concurrency
	// slot — so a busy or down primary falls through to its failover targets
	// instead of the client seeing a 503.
	reqlog.FromContext(r).SetRequested(model)
	engines := srv.engines.RouteModel(model)
	if len(engines) == 0 {
		// nil: nothing is configured, or no engine could be probed at all;
		// empty: engines were probed and none holds the model. Either way no
		// reachable engine serves it, so the client gets the same 404 it
		// always got for a model the fleet does not have.
		logModelNotFound(r, model)
		httpx.JSON(w, 404, openaiError(
			fmt.Sprintf("Model '%s' is not available on any configured engine", model),
			"invalid_request_error"))
		return
	}

	var (
		selected engine.Engine
		found    bool
	)
	for _, eng := range engines {
		// Same backpressure bound as before failover: wait up to 250ms for a
		// slot — long enough to absorb a momentary spike, short enough that
		// clients see a clear backpressure signal. TryAcquire blocks until
		// the context fires, so the timeout is what bounds the wait. With N
		// fallback engines the worst-case wait accumulates to about N×250ms;
		// acceptable for the small engine counts in practice.
		acqCtx, acqCancel := context.WithTimeout(r.Context(), 250*time.Millisecond)
		gotSlot := eng.TryAcquire(acqCtx)
		acqCancel()
		if gotSlot {
			selected, found = eng, true
			break
		}
		// Saturation per engine type, where the busy counter only shows that
		// *some* engine of a type refused. Cardinality is bounded by the
		// engine count.
		metrics.UpstreamBusy.WithLabelValues(eng.Type()).Inc()
	}
	if !found {
		// Every engine that holds the model is at its concurrency cap.
		w.Header().Set("Retry-After", "2")
		httpx.JSON(w, 503, openaiError("Engine busy, please retry", "api_error"))
		return
	}
	reqlog.FromContext(r).SetRouted(selected.Name(), selected.Type(), model)
	// In-flight gauge per engine name; the deferred pair returns the slot and
	// the gauge on every exit from this handler.
	metrics.EngineInflight.WithLabelValues(selected.Name()).Inc()
	defer func() {
		metrics.EngineInflight.WithLabelValues(selected.Name()).Dec()
		selected.Release()
	}()

	if engine.IsOMLX(selected) {
		// oMLX takes images only as data: URIs; see remote_images.go.
		messages = srv.inlineRemoteImages(r.Context(), messages)
	}
	engineReq := buildEngineRequest(selected, data, messages)
	// Backend MCP tools (see mcp.go): calls for them are executed here.
	session := srv.newMCPSession(selected, data, user)

	if streaming, _ := data["stream"].(bool); streaming {
		srv.streamCompletion(w, r, selected, engineReq, user.ID, model, messages, session, data)
		return
	}

	// Non-streaming. Passing the request context means a client that hangs up
	// cancels the upstream call, which releases the concurrency slot now
	// instead of up to the upstream timeout later.
	result, rounds, err := srv.chatWithMCP(r.Context(), selected, session, data, messages, engineReq)
	if err != nil {
		// Client gone: nothing to write, and this is not an upstream fault —
		// reporting it as a 502 would misattribute the failure in the metrics.
		if r.Context().Err() != nil {
			slog.Info("client disconnected before completion", "model", model, "user", user.ID)
			return
		}
		slog.Error("engine request", "err", err)
		reqlog.FromContext(r).SetUpstreamErr(err)
		writeOpenAIEngineFailure(w, err)
		return
	}

	// The engine's body is relayed as-is — typing it would mean dropping any
	// field this gateway does not model, and a passthrough that silently
	// truncates the upstream response is worse than an untyped one.
	var payload interface{} = result
	// What the model said before each backend MCP call is part of the
	// answer the client receives.
	if len(rounds) > 0 {
		prependRoundText(result, rounds)
	}
	reqlog.RecordCompletion(r, payload)

	// Raw values, not marshalled strings: the JSON encoding happens on the
	// writer goroutine, off this request's latency.
	srv.audit.LogInteraction(user.ID, messages, payload, model)
	httpx.JSON(w, 200, payload)
}

// ─────────────────────────────── API: Anthropic messages ──────────────────────

// handleMessages serves the Anthropic Messages API (POST /v1/messages), which
// is what Claude Code and the Anthropic SDKs call. The request is translated
// to the OpenAI shape and sent down the same path as /v1/chat/completions;
// see anthropic.go.
func (srv *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	user := userFromContext(r)
	if user == nil {
		writeAnthropicError(w, 401, "Invalid API key", "authentication_error")
		return
	}
	// The per-minute rate limit is enforced by RateLimit, like for
	// every other /v1/ route; one token per request, no inline check here.

	// The daily token quota is enforced here too, not just in
	// handleChatCompletions: CheckQuota sums consumption from both the OpenAI
	// and Anthropic completion paths, so a client that only calls /v1/messages
	// would otherwise burn quota with no gate. Same fail-open semantics.
	if q := srv.store.CheckQuota(user.Name); q.Exceeded() {
		writeAnthropicError(w, 429, "Daily token quota exceeded", "rate_limit_error")
		return
	}
	body, ok := srv.decodeAPIBody(w, r, writeAnthropicError)
	if !ok {
		return
	}
	model, _ := body["model"].(string)
	if model == "" {
		writeAnthropicError(w, 400, "'model' is required", "invalid_request_error")
		return
	}
	if _, ok := body["messages"].([]interface{}); !ok {
		writeAnthropicError(w, 400, "'messages' is required", "invalid_request_error")
		return
	}

	data, rawMsgs := anthropicToOpenAI(body)
	messages := srv.sanitizeMessages(rawMsgs)

	adapter, release, ok := srv.acquireEngine(w, r, model, writeAnthropicError)
	if !ok {
		return
	}
	defer release()

	if engine.IsOMLX(adapter) {
		// oMLX takes images only as data: URIs; see remote_images.go.
		messages = srv.inlineRemoteImages(r.Context(), messages)
	}
	engineReq := buildEngineRequest(adapter, data, messages)
	// Backend MCP tools (see mcp.go): calls for them are executed here, and
	// shown as mcp_tool_use / mcp_tool_result blocks when the client asks
	// for Anthropic's MCP blocks.
	session := srv.newMCPSession(adapter, data, user)
	showMCP := mcpBlocksRequested(r)

	if streaming, _ := data["stream"].(bool); streaming {
		// Asking the engine for usage is openAICompatRequest's job, and it
		// runs for every engine — so the Claude Code case (its
		// context window comes from message_delta.usage, and a stream without
		// usage would read as zero tokens) is covered from one place.
		srv.streamMessages(w, r, adapter, engineReq, user.ID, model, messages, thinkingRequested(body),
			session, data, showMCP)
		return
	}

	result, rounds, err := srv.chatWithMCP(r.Context(), adapter, session, data, messages, engineReq)
	if err != nil {
		if r.Context().Err() != nil {
			slog.Info("client disconnected before completion", "model", model, "user", user.ID)
			return
		}
		slog.Error("engine request", "err", err)
		reqlog.FromContext(r).SetUpstreamErr(err)
		writeAnthropicEngineFailure(w, err)
		return
	}
	msg, err := openAIToAnthropic(result, model)
	if err != nil {
		slog.Error("translate engine response", "err", err, "model", model)
		writeAnthropicError(w, 502, "Unexpected engine response", "api_error")
		return
	}
	if !thinkingRequested(body) {
		withoutThinking(msg)
	}
	if len(rounds) > 0 {
		msg.Content = append(mcpRoundBlocks(rounds, session, showMCP), msg.Content...)
	}
	recordAnthropicDetail(r, msg)
	srv.audit.LogInteraction(user.ID, messages, msg, model)
	httpx.JSON(w, 200, msg)
}

// streamMessages relays a streaming completion as Anthropic SSE events. It
// mirrors streamCompletion — same deadline, disconnect and audit handling —
// with anthropicStream turning each OpenAI chunk into typed events.
func (srv *Server) streamMessages(w http.ResponseWriter, r *http.Request, adapter engine.Engine,
	engineReq map[string]interface{}, userID int, model string,
	messages []map[string]interface{}, thinking bool, session *mcpSession, data map[string]interface{}, showMCP bool) {

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeAnthropicError(w, 500, "Streaming not supported", "api_error")
		return
	}

	deadline := engine.NewStreamDeadline(r.Context(), engine.StreamIdle, engine.StreamMax)
	defer deadline.Stop()

	stream, err := adapter.StreamChat(deadline.Context(), engineReq)
	if err != nil {
		if r.Context().Err() != nil {
			slog.Info("client disconnected before stream started", "model", model, "user", userID)
			return
		}
		slog.Error("engine stream", "err", err, "model", model)
		reqlog.FromContext(r).SetUpstreamErr(err)
		writeAnthropicEngineFailure(w, err)
		return
	}
	// The stream of the current round; each backend MCP round opens a new
	// one in the same message.
	current := stream
	defer func() { _ = current.Close() }()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)

	audit := streamAudit{limit: srv.cfg.MaxMsgLen}
	var outcome string
	defer func() {
		resp := audit.String()
		if outcome != "" {
			resp += "\n[" + outcome + "]"
		}
		srv.audit.LogInteraction(userID, messages, resp, model)
	}()

	send := func(events ...sseEvent) bool {
		for _, ev := range events {
			b, err := json.Marshal(ev.data)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.name, b); err != nil {
				return false
			}
		}
		flusher.Flush()
		return true
	}

	detail := reqlog.FromContext(r)
	detail.SetStreamed()

	tr := newAnthropicStream(model)
	tr.thinking = thinking
	tr.mcp = session
	tr.inputEstimate = estimateTokens(engineReq["messages"], engineReq["tools"])
	// Anthropic follows message_start with a ping, and keeps pinging while
	// the model is silent. Local engines can be silent for minutes while
	// they prefill a long prompt; without pings a client (or a proxy in
	// between) may give up on a connection that shows no sign of life.
	if !send(tr.start(), pingEvent) {
		outcome = "client disconnected"
		return
	}
	ping := time.NewTicker(pingInterval)
	defer ping.Stop()

	// relay streams one engine stream into the message. Recv runs on its own
	// goroutine so the loop can ping between chunks. It also touches the
	// deadline there, on the read, not after the write — the bound tracks
	// whether the engine is alive, not how fast this client drains — and
	// every touch stays on that one goroutine, which ends when Recv fails
	// (the stream's Close and deadline.stop guarantee it does). relay
	// reports false when the response is over (an error was sent, or the
	// client left).
	type recvResult struct {
		payload []byte
		meta    reqlog.ChunkMeta
		err     error
	}
	relay := func(stream engine.ChatStream) bool {
		results := make(chan recvResult)
		done := make(chan struct{})
		defer close(done)
		go func() {
			for {
				payload, meta, err := stream.Recv()
				if err == nil {
					deadline.Touch()
				}
				select {
				case results <- recvResult{payload, meta, err}:
				case <-done:
					return
				}
				if err != nil {
					return
				}
			}
		}()
		for {
			var res recvResult
			select {
			case <-ping.C:
				if !send(pingEvent) {
					outcome = "client disconnected"
					detail.SetOutcome(outcome)
					return false
				}
				continue
			case res = <-results:
			}
			if res.err == io.EOF {
				return true
			}
			if res.err != nil {
				// Anthropic's in-stream error event: the client surfaces it
				// instead of treating the truncated message as complete. The
				// deadline cause replaces the read error when the gateway
				// capped the stream, so the audit can tell that from a
				// transport failure.
				why := res.err
				if cause := deadline.Cause(); cause != nil {
					why = cause
				}
				slog.Error("engine stream read", "err", why, "model", model)
				send(sseEvent{"error", anthropicError(500, "Stream interrupted", "api_error")})
				outcome = "stream interrupted"
				detail.SetOutcome(outcome)
				detail.SetUpstreamErr(why)
				return false
			}
			if !send(tr.chunk(res.payload)...) {
				slog.Info("client disconnected mid-stream", "model", model, "user", userID)
				outcome = "client disconnected"
				detail.SetOutcome(outcome)
				return false
			}
			if res.meta.Output {
				detail.SetFirstToken()
			}
			detail.ApplyMeta(res.meta)
			audit.write(res.meta.AuditText)
		}
	}

	for round := 0; ; round++ {
		if !relay(current) {
			return
		}
		calls, text, clientCalled := tr.takeRound()
		// Done: no backend MCP call, the client must run its own calls
		// first (the backend ones are dropped), or the round limit is hit.
		if len(calls) == 0 || clientCalled || round >= srv.mcpMaxRounds() {
			break
		}
		if !send(tr.nextRound()...) {
			outcome = "client disconnected"
			return
		}
		// Tools can take a while; keep pinging meanwhile.
		resCh := make(chan []mcpResult, 1)
		go func() { resCh <- session.executeAll(deadline.Context(), calls) }()
		var results []mcpResult
	wait:
		for {
			select {
			case results = <-resCh:
				break wait
			case <-ping.C:
				if !send(pingEvent) {
					outcome = "client disconnected"
					return
				}
			}
		}
		deadline.Touch()
		if showMCP && !send(tr.mcpBlockEvents(calls, results)...) {
			outcome = "client disconnected"
			return
		}
		messages = appendMCPRound(messages, text, calls, results)
		engineReq = buildEngineRequest(adapter, data, messages)
		next, err := adapter.StreamChat(deadline.Context(), engineReq)
		if err != nil {
			slog.Error("engine stream (mcp round)", "err", err, "model", model)
			status, msg, errType := engineFailure(err)
			send(sseEvent{"error", anthropicError(status, msg, errType)})
			outcome = "stream interrupted"
			detail.SetOutcome(outcome)
			detail.SetUpstreamErr(err)
			return
		}
		_ = current.Close()
		current = next
	}
	if usage := tr.priorUsage.plus(tr.usage); usage.PromptTokens() > 0 || usage.OutputTokens > 0 {
		detail.SetTokens(usage.PromptTokens(), usage.OutputTokens)
	}
	send(tr.end()...)
}

// handleCountTokens serves POST /v1/messages/count_tokens.
//
// The count comes from the engine when it can give one: oMLX (and other
// servers that implement Anthropic's API) answer /v1/messages/count_tokens
// with their own tokenizer. Otherwise — an engine without the endpoint, or
// any failure within the time budget — it is estimateTokens'
// estimate, which errs on the high side, the safe direction for the
// compaction decision clients use it for. No concurrency slot is taken:
// counting is cheap and must not queue behind generations.
func (srv *Server) handleCountTokens(w http.ResponseWriter, r *http.Request) {
	user := userFromContext(r)
	if user == nil {
		writeAnthropicError(w, 401, "Invalid API key", "authentication_error")
		return
	}
	// Rate limited like the completion endpoints by RateLimit.
	body, ok := srv.decodeAPIBody(w, r, writeAnthropicError)
	if !ok {
		return
	}
	model, _ := body["model"].(string)
	if n, ok := srv.engineTokenCount(r.Context(), model, body); ok {
		httpx.JSON(w, 200, map[string]int{"input_tokens": n})
		return
	}
	httpx.JSON(w, 200, map[string]int{
		"input_tokens": estimateTokens(body["system"], body["messages"], body["tools"]),
	})
}

// engineTokenCount asks the first OpenAI-compatible engine holding model to
// count the request's tokens. The billing header is stripped first, as for a
// completion, so the count is of the prompt the engine will actually see.
func (srv *Server) engineTokenCount(ctx context.Context, model string, body map[string]interface{}) (int, bool) {
	var adapter *engine.OpenAICompatAdapter
	for _, e := range srv.engines.RouteModel(model) {
		if a, ok := e.(*engine.OpenAICompatAdapter); ok {
			adapter = a
			break
		}
	}
	if adapter == nil {
		return 0, false
	}
	req := make(map[string]interface{}, len(body))
	for k, v := range body {
		req[k] = v
	}
	if sys, ok := body["system"]; ok {
		req["system"] = systemPrompt(sys)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	result, err := adapter.PostJSON(ctx, "count_tokens", "/v1/messages/count_tokens", req)
	if err != nil {
		return 0, false
	}
	n := wire.ToInt(result["input_tokens"])
	return n, n > 0
}

// ─────────────────────────────── Shared admission ─────────────────────────────

// apiErrorWriter writes an error in one API's envelope. The admission steps
// below are shared by /v1/chat/completions and /v1/messages; only the shape
// of the error body differs between them.
type apiErrorWriter func(w http.ResponseWriter, status int, message, errType string)

func writeOpenAIError(w http.ResponseWriter, status int, message, errType string) {
	httpx.JSON(w, status, openaiError(message, errType))
}

func writeAnthropicError(w http.ResponseWriter, status int, message, errType string) {
	httpx.JSON(w, status, anthropicError(status, message, errType))
}

// engineFailure decides how a failed engine call reaches the client.
//
// An engine that refused the request (engine.UpstreamStatusError) passes its
// verdict on when the verdict is about the request: 400 and 422 as 400, plus
// 404, 413 and 429, each with the engine's own reason. Everything else — an
// unreachable engine, a 5xx, or a 401/403 that means the gateway's engine
// credentials are wrong, not the caller's — stays the 502 it always was, so
// no engine-side secret or misconfiguration detail leaks to API users.
func engineFailure(err error) (status int, message, errType string) {
	var ue *engine.UpstreamStatusError
	if errors.As(err, &ue) {
		msg := ue.Message
		switch ue.Status {
		case 400, 422:
			if msg == "" {
				msg = "The engine rejected the request"
			}
			return 400, msg, "invalid_request_error"
		case 404:
			if msg == "" {
				msg = "The engine does not serve this model"
			}
			return 404, msg, "invalid_request_error"
		case 413:
			if msg == "" {
				msg = "Request too large for the engine"
			}
			return 413, msg, "invalid_request_error"
		case 429:
			if msg == "" {
				msg = "The engine is rate limiting requests"
			}
			return 429, msg, "rate_limit_error"
		}
	}
	return 502, "Could not reach engine", "api_error"
}

func writeOpenAIEngineFailure(w http.ResponseWriter, err error) {
	status, msg, errType := engineFailure(err)
	writeOpenAIError(w, status, msg, errType)
}

// writeAnthropicEngineFailure is engineFailure in Anthropic's envelope, with
// one translation: a context-window overflow is worded the way Anthropic's API
// words it ("prompt is too long: …"), because that phrase is what Claude Code,
// Claude Desktop and Cowork match to compact the conversation and retry
// rather than show the user an error. oMLX already says it that way; vLLM,
// llama.cpp and LM Studio describe it in their own words.
func writeAnthropicEngineFailure(w http.ResponseWriter, err error) {
	status, msg, errType := engineFailure(err)
	if status == 400 && isContextOverflow(msg) && !strings.HasPrefix(strings.ToLower(msg), "prompt is too long") {
		msg = "prompt is too long: " + msg
	}
	writeAnthropicError(w, status, msg, errType)
}

// isContextOverflow recognises the engines' ways of saying the prompt does
// not fit the model's context window.
func isContextOverflow(msg string) bool {
	m := strings.ToLower(msg)
	for _, s := range []string{
		"prompt is too long", "context length", "context window", "context_length_exceeded",
		"maximum context", "exceeds the context", "exceed_context_size", "too many tokens",
	} {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}

// modelContextWindow reads a model's context window from an engine's model
// listing entry, under each name engines use for it; 0 when none is present.
func modelContextWindow(m map[string]interface{}) int {
	return engine.ContextWindow(m)
}

func stringField(m map[string]interface{}, key string) string {
	s, _ := m[key].(string)
	return s
}

// defaultMaxRequestBytes is the GW42_MAX_REQUEST_BYTES default: 32 MiB, the
// Anthropic Messages API's own request limit. See Config.MaxRequestBytes.
const defaultMaxRequestBytes = config.DefaultMaxRequestBytes

// maxRequestBytes is the configured body bound, or the default when the
// setting is unset or not positive (a zero Config, as in tests, included).
func (srv *Server) maxRequestBytes() int64 {
	if srv.cfg.MaxRequestBytes > 0 {
		return int64(srv.cfg.MaxRequestBytes)
	}
	return defaultMaxRequestBytes
}

// decodeAPIBody reads a bounded JSON object body. The bound is
// maxRequestBytes; truncateEngineInput then trims each message's text if
// GW42_MAX_INPUT_LENGTH is set.
func (srv *Server) decodeAPIBody(w http.ResponseWriter, r *http.Request, writeErr apiErrorWriter) (map[string]interface{}, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, srv.maxRequestBytes())
	var data map[string]interface{}
	if err := json.NewDecoder(r.Body).Decode(&data); err != nil || data == nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeErr(w, 413, "Request body too large", "invalid_request_error")
			return nil, false
		}
		writeErr(w, 400, "Invalid JSON body", "invalid_request_error")
		return nil, false
	}
	return data, true
}

// logModelNotFound names the model of a request that is answered 404 because
// no engine serves it, with the request ID that finds its request log row.
func logModelNotFound(r *http.Request, model string) {
	var id string
	if d := reqlog.FromContext(r); d != nil {
		id = d.ID
	}
	var user int
	if u := userFromContext(r); u != nil {
		user = u.ID
	}
	slog.Warn("model not available on any engine",
		"model", reqlog.TruncateTo(model, 256), "path", r.URL.Path, "user", user, "request_id", id)
}

// acquireEngine routes model to an engine and takes one of its concurrency
// slots. On success the caller must defer release; on failure the error has
// already been written.
//
// It fails over like handleChatCompletions: every engine that holds the
// model is tried in priority order, so a busy primary falls through to the
// next one instead of the client seeing a 503. Only when no engine reports
// the model does engineReg.SelectEngine decide, keeping its answers for those cases —
// the default engine for an empty model name or when no probe succeeded, a
// 404 for a model the probed fleet does not have, a 502 when nothing is
// configured.
func (srv *Server) acquireEngine(w http.ResponseWriter, r *http.Request, model string,
	writeErr apiErrorWriter) (adapter engine.Engine, release func(), ok bool) {

	reqlog.FromContext(r).SetRequested(model)
	candidates := srv.engines.RouteModel(model)
	if len(candidates) == 0 {
		fallback, rerr := srv.engines.SelectEngine(model)
		switch rerr {
		case engine.RouteNoEngines:
			writeErr(w, 502, "No engines configured", "api_error")
			return nil, nil, false
		case engine.RouteModelNotFound:
			logModelNotFound(r, model)
			writeErr(w, 404,
				fmt.Sprintf("Model '%s' is not available on any configured engine", model),
				"invalid_request_error")
			return nil, nil, false
		}
		candidates = []engine.Engine{fallback}
	}
	// Cap upstream concurrency. Wait up to 250ms per engine for a slot —
	// long enough to absorb a momentary spike, short enough that clients see
	// a clear backpressure signal.
	for _, eng := range candidates {
		acqCtx, acqCancel := context.WithTimeout(r.Context(), 250*time.Millisecond)
		gotSlot := eng.TryAcquire(acqCtx)
		acqCancel()
		if gotSlot {
			adapter = eng
			break
		}
		metrics.UpstreamBusy.WithLabelValues(eng.Type()).Inc()
	}
	if adapter == nil {
		reqlog.FromContext(r).SetRouted(candidates[0].Name(), candidates[0].Type(), model)
		w.Header().Set("Retry-After", "2")
		writeErr(w, 503, "Engine busy, please retry", "api_error")
		return nil, nil, false
	}
	reqlog.FromContext(r).SetRouted(adapter.Name(), adapter.Type(), model)
	// Saturation per engine, where the busy counter only shows that *some*
	// engine of a type refused. Cardinality is bounded by the engine count.
	metrics.EngineInflight.WithLabelValues(adapter.Name()).Inc()
	return adapter, func() {
		metrics.EngineInflight.WithLabelValues(adapter.Name()).Dec()
		adapter.Release()
	}, true
}

// buildEngineRequest builds the engine request body from the OpenAI-shaped
// request: the allow-listed parameters, minus the local-engine extensions
// when the engine is the OpenAI platform.
func buildEngineRequest(adapter engine.Engine, data map[string]interface{}, messages []map[string]interface{}) map[string]interface{} {
	req := openAICompatRequest(data, messages)
	// A Claude Desktop route alias (RouteAliasModel) names the local model the
	// engine serves under its own ID; the engine has never heard of the route,
	// so the request carries the local ID instead.
	if m, ok := data["model"].(string); ok {
		req["model"] = engine.RouteAliasModel(m)
	}
	// chat_template_kwargs is a local-engine extension (vLLM, oMLX, LM Studio,
	// llama.cpp); the OpenAI platform rejects unknown parameters, and the
	// Anthropic translation sends it on every request.
	if a, ok := adapter.(*engine.OpenAICompatAdapter); ok && isOpenAIPlatform(a.Config().BaseURL) {
		for _, key := range localOnlyParams {
			delete(req, key)
		}
	}
	return req
}

// localOnlyParams are local-engine extensions the OpenAI platform rejects as
// unknown parameters; buildEngineRequest withholds them from api.openai.com.
var localOnlyParams = []string{"chat_template_kwargs", "top_k", "min_p", "repetition_penalty", "thinking_budget"}

// isOpenAIPlatform reports whether baseURL is OpenAI's own API.
func isOpenAIPlatform(baseURL string) bool {
	u, err := url.Parse(baseURL)
	return err == nil && strings.EqualFold(u.Hostname(), "api.openai.com")
}

// openAICompatRequest builds the body for an OpenAI-compatible engine: the
// sanitised messages plus the client's parameters that are on the allow-list.
//
// model, messages and stream are set here and deliberately absent from the
// allow-list. messages used to be on it, which overwrote the sanitised slice
// with the client's raw one, so truncation never reached this engine type.
// stream is always a bool: the handler reads a missing value as "not
// streaming", and forwarding the absence as null would leave the upstream to
// decide — or, on a strict one, reject the request.
//
// A stream carries usage only if the engine was asked for it, so this is where
// the gateway asks. Without include_usage every streamed completion to this
// engine type logs zero tokens, which the request log and the usage panel both
// read as a free request rather than an unmeasured one. This is the single
// owner for both front-ends, since buildEngineRequest routes here for every
// engine. A caller's own stream_options sub-fields are carried through, with
// include_usage forced on — usage on a response the gateway is auditing is
// never unwanted, and an accurate audit is not negotiable.
func openAICompatRequest(data map[string]interface{}, messages []map[string]interface{}) map[string]interface{} {
	streaming, _ := data["stream"].(bool)
	req := map[string]interface{}{
		"model":    data["model"],
		"messages": messages,
		"stream":   streaming,
	}
	for key := range data {
		switch key {
		case "temperature", "top_p", "seed", "max_tokens",
			"max_completion_tokens", "frequency_penalty", "presence_penalty", "stop",
			"provider_options", "response_format", "service_tier", "logit_bias", "tools",
			"tool_choice", "logprobs", "top_logprobs", "parallel_tool_calls",
			"user", "n",
			// Reasoning controls. reasoning_effort is OpenAI's own; vLLM, oMLX
			// and LM Studio read chat_template_kwargs — the only way to set
			// e.g. Qwen3's enable_thinking per request. Forwarded only when the
			// client sends them, so a strict upstream never sees them unasked.
			"reasoning_effort", "chat_template_kwargs",
			// The rest of OpenAI's chat parameters, including the legacy
			// function-calling pair, for engines that implement them.
			"verbosity", "metadata", "store", "modalities", "audio", "prediction",
			"functions", "function_call", "web_search_options",
			// Sampler and reasoning extensions local servers (vLLM, oMLX,
			// llama.cpp, LM Studio) accept; see localOnlyParams.
			"top_k", "min_p", "repetition_penalty", "thinking_budget":
			req[key] = data[key]
		}
	}
	if streaming {
		// Copied rather than written through: the decoded request belongs to
		// the caller, and sanitizeContent established that these builders do not
		// mutate it behind the caller's back.
		client, _ := data["stream_options"].(map[string]interface{})
		so := make(map[string]interface{}, len(client)+1)
		for k, v := range client {
			so[k] = v
		}
		so["include_usage"] = true
		req["stream_options"] = so
	}
	return req
}

// streamCompletion relays a streaming completion to the client as SSE.
//
// The wire format lives here rather than in each adapter: both engine types
// now hand back a ChatStream of OpenAI-shaped payloads, so framing, flushing,
// the terminating [DONE] and the audit record are written once instead of
// being duplicated (and drifting) per adapter.
func (srv *Server) streamCompletion(w http.ResponseWriter, r *http.Request, adapter engine.Engine,
	engineReq map[string]interface{}, userID int, model string,
	messages []map[string]interface{}, session *mcpSession, data map[string]interface{}) {

	flusher, ok := w.(http.Flusher)
	if !ok {
		httpx.JSON(w, 500, openaiError("Streaming not supported", "api_error"))
		return
	}

	// The adapter's stream outlives StreamChat, so the deadline is owned here.
	// It bounds silence rather than total duration (see engine.StreamDeadline): the
	// old whole-stream cap cut healthy generations. Deriving from r.Context()
	// still means a client hanging up cancels the upstream read immediately,
	// which releases the engine's concurrency slot at once.
	deadline := engine.NewStreamDeadline(r.Context(), engine.StreamIdle, engine.StreamMax)
	defer deadline.Stop()

	stream, err := adapter.StreamChat(deadline.Context(), engineReq)
	if err != nil {
		// Nothing has been written yet, so a real status code is still
		// possible — better than a 200 carrying an error-shaped SSE frame,
		// which is what the old per-adapter code had to do. Only the request
		// context says whether the client left; a deadline that fired here is
		// reported upstream instead.
		if r.Context().Err() != nil {
			slog.Info("client disconnected before stream started", "model", model, "user", userID)
			return
		}
		slog.Error("engine stream", "err", err, "model", model)
		reqlog.FromContext(r).SetUpstreamErr(err)
		writeOpenAIEngineFailure(w, err)
		return
	}
	// The stream of the current round; each backend MCP round opens a new
	// one in the same response.
	current := stream
	defer func() { _ = current.Close() }()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	// Audited on every exit from here on, including a client that hangs up:
	// the interaction log is a record of what each client was told, and a
	// partial answer is still something it was told. outcome marks a
	// completion that did not end normally.
	audit := streamAudit{limit: srv.cfg.MaxMsgLen}
	var outcome string
	detail := reqlog.FromContext(r)
	detail.SetStreamed()
	defer func() {
		resp := audit.String()
		if outcome != "" {
			resp += "\n[" + outcome + "]"
			detail.SetOutcome(outcome)
		}
		srv.audit.LogInteraction(userID, messages, resp, model)
	}()

	// With backend MCP tools in play, chunks are rewritten (see
	// openAIStreamFilter); without, they are relayed exactly as the engine
	// sent them.
	var filter *openAIStreamFilter
	if session != nil {
		filter = newOpenAIStreamFilter(session)
	}
	writeData := func(payload []byte) bool {
		if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
			// Client went away mid-stream. Returning unwinds the deferred
			// Close and Release rather than writing into a dead connection
			// for the rest of the completion.
			slog.Info("client disconnected mid-stream", "model", model, "user", userID)
			outcome = "client disconnected"
			return false
		}
		flusher.Flush()
		return true
	}
	writeStreamError := func(msg string) {
		if b, mErr := json.Marshal(openaiError(msg, "api_error")); mErr == nil {
			fmt.Fprintf(w, "data: %s\n\n", b)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}

	// relay copies one engine stream; false means the response is over.
	relay := func(stream engine.ChatStream) bool {
		for {
			payload, meta, err := stream.Recv()
			if err == io.EOF {
				return true
			}
			if err != nil {
				// Headers are already out, so the status cannot change.
				// Emitting an error frame before [DONE] is the only way to
				// tell a client that the completion it received is truncated.
				//
				// The deadline cause replaces the read error when the gateway
				// itself ended the stream: Recv can only report a cancelled
				// read, which would hide that this was a timeout rather than
				// a network failure.
				why := err
				if cause := deadline.Cause(); cause != nil {
					why = cause
				}
				slog.Error("engine stream read", "err", why, "model", model)
				outcome = "stream interrupted"
				detail.SetUpstreamErr(why)
				writeStreamError("Stream interrupted")
				return false
			}
			// Touched on the read, not after the write: the bound measures
			// whether the engine is alive, and a client that drains slowly
			// must not get its own completion killed for reading it carefully.
			deadline.Touch()
			detail.ApplyMeta(meta)
			if filter != nil {
				if payload = filter.filter(payload); payload == nil {
					continue
				}
			}
			if !writeData(payload) {
				return false
			}
			if meta.Output {
				detail.SetFirstToken()
			}
			// Recorded after the write succeeds, so the audit holds what
			// reached the client rather than what the engine produced. The
			// text was extracted by the adapter while it parsed the frame —
			// no second unmarshal here.
			audit.write(meta.AuditText)
		}
	}

	for round := 0; ; round++ {
		if !relay(current) {
			return
		}
		if filter == nil {
			break
		}
		calls, text, clientCalled := filter.takeRound()
		if len(calls) == 0 || clientCalled || round >= srv.mcpMaxRounds() {
			break
		}
		// Tools can take a while; SSE comments keep the connection alive
		// (OpenAI clients ignore them).
		resCh := make(chan []mcpResult, 1)
		go func() { resCh <- session.executeAll(deadline.Context(), calls) }()
		keepAlive := time.NewTicker(pingInterval)
		var results []mcpResult
	wait:
		for {
			select {
			case results = <-resCh:
				break wait
			case <-keepAlive.C:
				if _, err := fmt.Fprint(w, ": running backend MCP tools\n\n"); err != nil {
					keepAlive.Stop()
					outcome = "client disconnected"
					return
				}
				flusher.Flush()
			}
		}
		keepAlive.Stop()
		deadline.Touch()
		messages = appendMCPRound(messages, text, calls, results)
		engineReq = buildEngineRequest(adapter, data, messages)
		next, err := adapter.StreamChat(deadline.Context(), engineReq)
		if err != nil {
			slog.Error("engine stream (mcp round)", "err", err, "model", model)
			outcome = "stream interrupted"
			detail.SetUpstreamErr(err)
			_, msg, _ := engineFailure(err)
			writeStreamError(msg)
			return
		}
		_ = current.Close()
		current = next
		filter.nextRound()
	}

	if filter != nil {
		for _, payload := range filter.finalChunks() {
			if !writeData(payload) {
				return
			}
		}
		if in, out := filter.tokens(); in > 0 || out > 0 {
			detail.SetTokens(in, out)
		}
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
	flusher.Flush()
}

// sanitizeMessages bounds each message's text and keeps the fields a chat
// message can legitimately carry.
//
// It used to rebuild every message as {role, content-as-string}. That
// silently broke tool use for every engine type: an assistant turn lost its
// tool_calls and a tool result lost its tool_call_id, so the second request of
// any tool loop was rejected upstream. Array content (text and image parts)
// was flattened to "" for the same reason.
func (srv *Server) sanitizeMessages(messages []interface{}) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(messages))
	for _, m := range messages {
		msg, ok := m.(map[string]interface{})
		if !ok {
			continue
		}
		role, _ := msg["role"].(string)
		clean := map[string]interface{}{
			"role":    role,
			"content": srv.sanitizeContent(msg["content"]),
		}
		for _, key := range []string{"name", "tool_call_id", "tool_calls", "function_call"} {
			if v, ok := msg[key]; ok && v != nil {
				clean[key] = v
			}
		}
		// An assistant turn that only calls tools has null content in the
		// OpenAI schema; keep it null there. Anywhere else, absent content
		// becomes "" — what this function always sent — since strict
		// upstreams reject a user message whose content is null.
		if clean["content"] == nil && clean["tool_calls"] == nil && clean["function_call"] == nil {
			clean["content"] = ""
		}
		out = append(out, clean)
	}
	return out
}

// sanitizeContent truncates (truncateEngineInput) the text in a message's
// content, which is either a
// string or an array of typed parts. Parts are copied, never edited in place,
// so the caller's decoded request is not modified behind its back. Non-text
// parts pass through: their size is already bounded by the request body limit.
func (srv *Server) sanitizeContent(content interface{}) interface{} {
	switch c := content.(type) {
	case string:
		return srv.truncateEngineInput(c)
	case []interface{}:
		parts := make([]interface{}, 0, len(c))
		for _, p := range c {
			part, ok := p.(map[string]interface{})
			if !ok {
				continue
			}
			if text, isText := part["text"].(string); isText && part["type"] == "text" {
				cp := make(map[string]interface{}, len(part))
				for k, v := range part {
					cp[k] = v
				}
				cp["text"] = srv.truncateEngineInput(text)
				part = cp
			}
			parts = append(parts, part)
		}
		return parts
	}
	return nil
}

// streamAudit accumulates a streamed completion for the interaction log from
// the audit text each chunk carries (see ChatStream.Recv): content deltas
// joined, and each tool call as "[tool_call name] arguments".
//
// It is capped at limit bytes because a stream has no length bound of its
// own, and enqueueInteractionLog would truncate to MaxMsgLen anyway —
// buffering past that only costs memory.
type streamAudit struct {
	limit int
	buf   strings.Builder
}

// write appends s up to the limit, cutting on a rune boundary.
func (a *streamAudit) write(s string) {
	room := a.limit - a.buf.Len()
	if room <= 0 || s == "" {
		return
	}
	if len(s) > room {
		for room > 0 && !utf8.RuneStart(s[room]) {
			room--
		}
		s = s[:room]
	}
	a.buf.WriteString(s)
}

func (a *streamAudit) String() string { return strings.TrimPrefix(a.buf.String(), "\n") }

// truncateEngineInput caps the text of a message sent to an engine at
// MaxInputLen bytes, on a rune boundary; MaxInputLen <= 0 (the default) sends
// it whole. This used to be truncateInput — the audit log's limit — so every
// message over 256 KB reached the model cut short without a word: a large
// tool result or pasted document silently lost its tail. What reaches the
// model is now bounded only by GW42_MAX_REQUEST_BYTES unless an operator
// sets a per-message limit on purpose.
func (srv *Server) truncateEngineInput(text string) string {
	if srv.cfg.MaxInputLen <= 0 {
		return text
	}
	return auth.TruncateAt(text, srv.cfg.MaxInputLen)
}
