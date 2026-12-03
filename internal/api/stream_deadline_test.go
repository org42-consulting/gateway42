package api

import (
	"context"
	"gateway42/internal/engine"
	"gateway42/internal/reqlog"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A stream used to be bounded by one wall-clock cap over its whole duration. On
// the local engine, which generated ~58 tokens/s, 120s is roughly 6.9k output
// tokens — so a long agent completion was cut mid-sentence and its client told
// "Stream interrupted" after already receiving thousands of good tokens. The
// bound is about silence now, not elapsed time: an engine that keeps sending
// bytes is alive however long it takes, and one that stops sending them is dead
// however little time has passed.

// withStreamBounds points the two stream bounds at test lengths and restores
// them afterwards. Not parallel-safe — they are process-wide.
func withStreamBounds(t *testing.T, idle, overall time.Duration) {
	t.Helper()
	prevIdle, prevMax := engine.StreamIdle, engine.StreamMax
	engine.StreamIdle, engine.StreamMax = idle, overall
	t.Cleanup(func() { engine.StreamIdle, engine.StreamMax = prevIdle, prevMax })
}

// quietChunkStream emits one chunk every step, then either ends (hang=false) or
// blocks until its context fires the way a read on a stalled engine does.
type quietChunkStream struct {
	ctx      context.Context
	step     time.Duration
	chunks   int
	hang     bool
	provided int
	closed   bool
	// stalled records that a read was cut short by the context rather than by
	// the stream ending on its own — proof that a capped stream releases the
	// upstream read instead of merely being abandoned.
	stalled bool
}

func (s *quietChunkStream) Recv() ([]byte, reqlog.ChunkMeta, error) {
	// Both cancellation returns report ctx.Err(), never the cause: that is
	// what a cancelled body read does, and it is why the handler must read the
	// deadline's cause itself rather than infer one from this error.
	if s.provided >= s.chunks {
		if !s.hang {
			return nil, reqlog.ChunkMeta{}, io.EOF
		}
		<-s.ctx.Done()
		s.stalled = true
		return nil, reqlog.ChunkMeta{}, s.ctx.Err()
	}
	// A read on a live connection dies the moment its context does, so waiting
	// for the next chunk has to watch for cancellation rather than sleep past
	// it. Without this the fake keeps producing after a cap, and the handler
	// has nothing to notice.
	if err := s.ctx.Err(); err != nil {
		s.stalled = true
		return nil, reqlog.ChunkMeta{}, err
	}
	select {
	case <-time.After(s.step):
	case <-s.ctx.Done():
		s.stalled = true
		return nil, reqlog.ChunkMeta{}, s.ctx.Err()
	}
	s.provided++
	text := strings.Repeat("x", s.provided)
	payload := `{"choices":[{"index":0,"delta":{"content":"` + text + `"}}]}`
	// Usage rides the terminal frame in both wire formats; carrying it here
	// keeps the loop's applyMeta on the path these tests exercise.
	meta := reqlog.ChunkMeta{AuditText: text, OutTokens: s.provided}
	if s.provided == s.chunks {
		meta.InTokens = 11
	}
	return []byte(payload), meta, nil
}

func (s *quietChunkStream) Close() error { s.closed = true; return nil }

// streamEngine hands StreamChat's context to its scripted stream, which is how a
// fake can block on cancellation the way a real upstream read does.
type streamEngine struct {
	stream engine.ChatStream
}

func (e *streamEngine) Type() string          { return engine.TypeOpenAICompat }
func (e *streamEngine) Name() string          { return "paced" }
func (e *streamEngine) BaseURL() string       { return "http://paced" }
func (e *streamEngine) Status() (bool, error) { return true, nil }
func (e *streamEngine) ListModels() ([]map[string]interface{}, error) {
	return nil, nil
}
func (e *streamEngine) Chat(context.Context, map[string]interface{}) (map[string]interface{}, error) {
	return nil, nil
}
func (e *streamEngine) StreamChat(ctx context.Context, _ map[string]interface{}) (engine.ChatStream, error) {
	if s, ok := e.stream.(*quietChunkStream); ok {
		s.ctx = ctx
	}
	return e.stream, nil
}
func (e *streamEngine) TryAcquire(context.Context) bool { return true }
func (e *streamEngine) Release()                        {}

// ─────────────────────────── the deadline primitive ───────────────────────────

// ───────────────────────────── through the handler ────────────────────────────

// runPacedStream drives streamCompletion with a stream that produces at a fixed
// pace and then either ends or falls silent.
func runPacedStream(t *testing.T, chunks int, step time.Duration, hang bool) (*httptest.ResponseRecorder, *reqlog.Detail, *quietChunkStream) {
	t.Helper()
	withMaxMsgLen(t, 1000)
	drainInteractionLog()

	s := &quietChunkStream{chunks: chunks, step: step, hang: hang}
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	d, r := reqlog.New(r)
	w := httptest.NewRecorder()
	testServer().streamCompletion(w, r, &streamEngine{stream: s}, nil, 7, "paced-model",
		[]map[string]interface{}{{"role": "user", "content": "hi"}}, nil, nil)
	return w, d, s
}

// TestActiveStreamOutlivesTheIdleGap is the chat42-mac-studio case: a completion
// that runs long while producing tokens reaches [DONE] instead of an error frame.
func TestActiveStreamOutlivesTheIdleGap(t *testing.T) {
	idle := 120 * time.Millisecond
	withStreamBounds(t, idle, 10*time.Second)

	start := time.Now()
	w, d, s := runPacedStream(t, 8, idle/3, false) // ~2.7x the idle gap, each read inside it
	elapsed := time.Since(start)

	body := w.Body.String()
	if !strings.Contains(body, "data: [DONE]") {
		t.Errorf("body ended without [DONE] after %v (idle gap %v): %s", elapsed, idle, body)
	}
	if strings.Contains(body, "Stream interrupted") {
		t.Errorf("a producing stream was interrupted after %v (idle gap %v): %s", elapsed, idle, body)
	}
	if elapsed < 2*idle {
		t.Errorf("ran %v, want well past the %v idle gap to prove the bound is per-gap", elapsed, idle)
	}
	if d.Outcome != "" {
		t.Errorf("outcome = %q, want empty for a completion that finished", d.Outcome)
	}
	if d.UpstreamErr != "" {
		t.Errorf("upstream_error = %q, want empty", d.UpstreamErr)
	}
	if d.InTokens != 11 || d.OutTokens != 8 {
		t.Errorf("tokens = %d/%d, want 11/8 carried through the loop", d.InTokens, d.OutTokens)
	}
	if !s.closed {
		t.Error("stream was not closed")
	}
}

// TestStalledStreamIsCappedAndAudited keeps the case the old cap got right, and
// closes the gap that made it undiagnosable: an engine that stops mid-stream is
// cut, and the row now says why.
func TestStalledStreamIsCappedAndAudited(t *testing.T) {
	idle := 60 * time.Millisecond
	withStreamBounds(t, idle, 10*time.Second)

	start := time.Now()
	w, d, s := runPacedStream(t, 2, time.Millisecond, true) // two frames, then silence
	elapsed := time.Since(start)

	body := w.Body.String()
	errAt := strings.Index(body, "Stream interrupted")
	if errAt < 0 {
		t.Errorf("body has no error frame for a stalled stream: %s", body)
	}
	// The terminator still follows the error frame — that is the existing SSE
	// contract, so a client stops waiting rather than hanging on a closed
	// stream. What matters is that it follows: a client that saw [DONE] first
	// would take the truncated answer as complete.
	if doneAt := strings.Index(body, "data: [DONE]"); errAt >= 0 && (doneAt < 0 || doneAt < errAt) {
		t.Errorf("error frame must precede the terminator: %s", body)
	}
	if d.Outcome != "stream interrupted" {
		t.Errorf("outcome = %q, want \"stream interrupted\"", d.Outcome)
	}
	if !strings.Contains(d.UpstreamErr, engine.ErrStreamIdle.Error()) {
		t.Errorf("upstream_error = %q, want it to name %q", d.UpstreamErr, engine.ErrStreamIdle)
	}
	if elapsed < idle || elapsed > 5*time.Second {
		t.Errorf("capped after %v, want just past the %v idle gap", elapsed, idle)
	}
	if !s.stalled {
		t.Error("the upstream read was never cancelled — the engine slot is still held")
	}
	// The two frames that did arrive must still be what the client was told.
	if got := auditedResponse(t, onlyInteractionRow(t)); !strings.Contains(got, "xx") {
		t.Errorf("interaction log lost the partial text: %q", got)
	}
}

// TestClientDisconnectIsNotRecordedAsTimeout keeps the two outcomes apart at the
// handler level: a failed write is a disconnect, whatever the deadline says.
func TestClientDisconnectIsNotRecordedAsTimeout(t *testing.T) {
	withStreamBounds(t, 10*time.Second, time.Minute)
	withMaxMsgLen(t, 1000)
	drainInteractionLog()

	s := &quietChunkStream{chunks: 5, step: time.Millisecond}
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	d, r := reqlog.New(r)
	w := &failingWriter{ResponseRecorder: httptest.NewRecorder()}
	testServer().streamCompletion(w, r, &streamEngine{stream: s}, nil, 7, "paced-model",
		[]map[string]interface{}{{"role": "user", "content": "hi"}}, nil, nil)

	if d.Outcome != "client disconnected" {
		t.Errorf("outcome = %q, want \"client disconnected\"", d.Outcome)
	}
	if d.UpstreamErr != "" {
		t.Errorf("upstream_error = %q, want empty for a client that hung up", d.UpstreamErr)
	}
	if !s.closed {
		t.Error("stream was not closed after the client left")
	}
}

// onlyInteractionRow drains the interaction queue and requires exactly one row.
func onlyInteractionRow(t *testing.T) interactionLogEntry {
	t.Helper()
	rows := drainInteractionLog()
	if len(rows) != 1 {
		t.Fatalf("got %d interaction rows, want 1", len(rows))
	}
	return rows[0]
}
