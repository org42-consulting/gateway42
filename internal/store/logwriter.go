package store

import (
	"context"
	"encoding/json"
	"fmt"
	"gateway42/internal/metrics"
	"gateway42/internal/reqlog"
	"log/slog"
	"time"
)

// Async batched log writers. Replaces fire-and-forget `go s.w.Exec(...)` calls
// that, with the single-writer pool, used to back up and exhaust goroutines
// under load.
//
// Two queues feed two worker goroutines. Each worker:
//   - drains until either flushThreshold entries are buffered OR
//     flushInterval has elapsed since the first buffered entry
//   - writes the entire batch in one transaction
//
// On overflow, entries are dropped and a counter is incremented. Dropping
// a log line is preferable to OOM-ing under burst.

const (
	logQueueSize   = 1024
	flushInterval  = 500 * time.Millisecond
	flushThreshold = 100
)

// --- interaction logs ---

// prompt and response stay unencoded until the writer flushes them: a
// completion's payload can be hundreds of KB, and marshalling it on the
// request goroutine added that cost to the client's latency for a value only
// the DB ever reads. Strings pass through as-is (the stream path assembles its
// response text chunk by chunk); everything else is marshalled here.
type interactionLogEntry struct {
	userID   int
	model    string
	prompt   interface{}
	response interface{}
	ts       string
}

func (s *Store) enqueueInteractionLog(userID int, prompt, response interface{}, model string) {
	e := interactionLogEntry{
		userID:   userID,
		model:    model,
		prompt:   prompt,
		response: response,
		ts:       time.Now().UTC().Format(time.RFC3339),
	}
	select {
	case s.chInteraction <- e:
	default:
		s.droppedInteraction.Add(1)
		metrics.LogsDropped.WithLabelValues("interaction").Inc()
	}
}

// auditField renders one audit value for storage, truncating to MaxMsgLen.
// A string is already rendered and must not be re-marshalled — that would
// wrap it in quotes and escape its content a second time.
func (s *Store) auditField(v interface{}) string {
	if str, ok := v.(string); ok {
		return s.truncate(str)
	}
	return s.truncate(marshalAudit(v))
}

func (s *Store) flushInteractionBatch(batch []interactionLogEntry) {
	if len(batch) == 0 {
		return
	}
	tx, err := s.w.Begin()
	if err != nil {
		slog.Error("interaction log tx", "err", err)
		return
	}
	stmt, err := tx.Prepare("INSERT INTO logs(user_id, model, prompt, response, ts) VALUES(?,?,?,?,?)")
	if err != nil {
		tx.Rollback()
		slog.Error("interaction log prepare", "err", err)
		return
	}
	for _, e := range batch {
		if _, err := stmt.Exec(e.userID, e.model, s.auditField(e.prompt), s.auditField(e.response), e.ts); err != nil {
			slog.Error("interaction log exec", "err", err)
		}
	}
	// Commit closes statements prepared on the transaction anyway, so this is
	// belt and braces — but on a pool pinned to one connection a close that
	// fails is the first sign that connection is unhealthy, and the commit
	// error that follows will not say why.
	if err := stmt.Close(); err != nil {
		slog.Warn("interaction log stmt close", "err", err)
	}
	if err := tx.Commit(); err != nil {
		slog.Error("interaction log commit", "err", err)
	}
}

// --- request logs ---

type requestLogEntry struct {
	ts       string
	method   string
	path     string
	clientIP string
	userName string
	status   int
	detail   *reqlog.Detail
}

func (s *Store) enqueueRequestLog(method, path, clientIP, userName string, status int, detail *reqlog.Detail) {
	e := requestLogEntry{
		ts:       time.Now().UTC().Format(time.RFC3339),
		method:   method,
		path:     path,
		clientIP: clientIP,
		userName: userName,
		status:   status,
		detail:   detail,
	}
	select {
	case s.chRequest <- e:
	default:
		s.droppedRequest.Add(1)
		metrics.LogsDropped.WithLabelValues("request").Inc()
	}
}

func (s *Store) flushRequestBatch(batch []requestLogEntry) {
	if len(batch) == 0 {
		return
	}
	tx, err := s.w.Begin()
	if err != nil {
		slog.Error("request log tx", "err", err)
		return
	}
	stmt, err := tx.Prepare(`INSERT INTO request_logs(
			ts, method, path, client_ip, user_name, status_code,
			request_id, model_requested, model_served, engine_name, engine_type,
			streamed, ttft_ms, duration_ms, in_tokens, out_tokens,
			stop_reason, outcome, upstream_error, user_agent)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		tx.Rollback()
		slog.Error("request log prepare", "err", err)
		return
	}
	for _, e := range batch {
		var (
			requestID, modelReq, modelServed, engineName, engineType string
			stopReason, outcome, upstreamErr, userAgent              string
			streamed                                                 int
			ttftMS, durationMS, inTok, outTok                        int
		)
		if d := e.detail; d != nil {
			requestID, modelReq, modelServed = d.ID, d.ModelRequested, d.ModelServed
			engineName, engineType = d.EngineName, d.EngineType
			stopReason, outcome = d.StopReason, d.Outcome
			upstreamErr, userAgent = d.UpstreamErr, d.UserAgent
			inTok, outTok = d.InTokens, d.OutTokens
			durationMS = int(d.Duration.Milliseconds())
			if d.Streamed {
				streamed = 1
			}
			if d.TTFT != 0 {
				ttftMS = int(d.TTFT.Milliseconds())
			}
		}
		if _, err := stmt.Exec(e.ts, e.method, e.path, e.clientIP, e.userName, e.status,
			requestID, modelReq, modelServed, engineName, engineType,
			streamed, ttftMS, durationMS, inTok, outTok,
			stopReason, outcome, upstreamErr, userAgent); err != nil {
			slog.Error("request log exec", "err", err)
		}
	}
	// Commit closes statements prepared on the transaction anyway, so this is
	// belt and braces — but on a pool pinned to one connection a close that
	// fails is the first sign that connection is unhealthy, and the commit
	// error that follows will not say why.
	if err := stmt.Close(); err != nil {
		slog.Warn("request log stmt close", "err", err)
	}
	if err := tx.Commit(); err != nil {
		slog.Error("request log commit", "err", err)
	}
}

// --- generic worker loop ---

func (s *Store) runInteractionWriter(ctx context.Context) {
	batch := make([]interactionLogEntry, 0, flushThreshold)
	timer := time.NewTimer(time.Hour) // initially long; reset when first item arrives
	timer.Stop()
	timerActive := false

	flush := func() {
		if len(batch) > 0 {
			s.flushInteractionBatch(batch)
			batch = batch[:0]
		}
		if timerActive {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timerActive = false
		}
	}

	for {
		select {
		case <-ctx.Done():
			// Drain remaining buffered entries best-effort.
			for {
				select {
				case e := <-s.chInteraction:
					batch = append(batch, e)
				default:
					flush()
					return
				}
			}
		case e := <-s.chInteraction:
			batch = append(batch, e)
			if !timerActive {
				timer.Reset(flushInterval)
				timerActive = true
			}
			if len(batch) >= flushThreshold {
				flush()
			}
		case <-timer.C:
			timerActive = false
			flush()
		}
	}
}

func (s *Store) runRequestWriter(ctx context.Context) {
	batch := make([]requestLogEntry, 0, flushThreshold)
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	timerActive := false

	flush := func() {
		if len(batch) > 0 {
			s.flushRequestBatch(batch)
			batch = batch[:0]
		}
		if timerActive {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timerActive = false
		}
	}

	for {
		select {
		case <-ctx.Done():
			for {
				select {
				case e := <-s.chRequest:
					batch = append(batch, e)
				default:
					flush()
					return
				}
			}
		case e := <-s.chRequest:
			batch = append(batch, e)
			if !timerActive {
				timer.Reset(flushInterval)
				timerActive = true
			}
			if len(batch) >= flushThreshold {
				flush()
			}
		case <-timer.C:
			timerActive = false
			flush()
		}
	}
}

// refusalFlushInterval is how often the rate-limit refusal counts are written.
const refusalFlushInterval = 5 * time.Second

// StartLogWriters launches the two writer goroutines and the rate-limit
// refusal flusher. They terminate when ctx is cancelled. The returned function
// blocks until all three have drained.
func (s *Store) StartLogWriters(ctx context.Context) (waitDone func()) {
	done := make(chan struct{}, 3)
	go func() { s.runInteractionWriter(ctx); done <- struct{}{} }()
	go func() { s.runRequestWriter(ctx); done <- struct{}{} }()
	go func() { s.runRefusalFlusher(ctx, refusalFlushInterval); done <- struct{}{} }()

	// Periodic log of drops (every minute) so operators see backpressure.
	go func() {
		t := time.NewTicker(1 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if di := s.droppedInteraction.Swap(0); di > 0 {
					slog.Warn("dropped interaction logs in last minute", "count", di)
				}
				if dr := s.droppedRequest.Swap(0); dr > 0 {
					slog.Warn("dropped request logs in last minute", "count", dr)
				}
			}
		}
	}()

	return func() {
		<-done
		<-done
		<-done
	}
}

// marshalAudit renders v as JSON for audit logging. Falls back to a Go-format
// string on marshal failure so we never lose the log entry.
func marshalAudit(v interface{}) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}
