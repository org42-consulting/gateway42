package api

import (
	"gateway42/internal/engine"
	"gateway42/internal/reqlog"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The request log used to answer "who called what when". These pin the detail
// columns: the routing, timing and token facts handlers now hand to the log,
// the correlation header the client sees, and the migration that gives an
// existing database the new shape.

func TestRequestDetailFlowsToLogEntry(t *testing.T) {
	drainRequestLog()

	// A handler standing in for the real path: route, stream a first token,
	// record usage.
	h := testServer().RequestLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d := reqlog.FromContext(r)
		if d == nil {
			t.Fatal("handler has no detail collector")
		}
		d.SetRouted("omlx", "openai-compat", "qwen3")
		d.SetStreamed()
		d.SetFirstToken()
		d.ApplyMeta(reqlog.ChunkMeta{Model: "qwen3:8b", Finish: "length", InTokens: 120, OutTokens: 340})
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("User-Agent", "claude-cli/2.0")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	entries := drainRequestLog()
	if len(entries) != 1 {
		t.Fatalf("got %d log entries, want 1", len(entries))
	}
	e := entries[0]
	d := e.detail
	if d == nil {
		t.Fatal("log entry has no detail")
	}
	if !strings.HasPrefix(d.ID, "req_") {
		t.Errorf("request id = %q, want req_ prefix", d.ID)
	}
	if got := rec.Header().Get("X-Request-ID"); got != d.ID {
		t.Errorf("X-Request-ID = %q, want the row's id %q", got, d.ID)
	}
	if d.EngineName != "omlx" || d.EngineType != "openai-compat" || d.ModelRequested != "qwen3" {
		t.Errorf("routing = %s/%s/%s", d.EngineName, d.EngineType, d.ModelRequested)
	}
	if d.ModelServed != "qwen3:8b" {
		t.Errorf("model served = %q, want qwen3:8b", d.ModelServed)
	}
	if !d.Streamed || d.StopReason != "length" || d.InTokens != 120 || d.OutTokens != 340 {
		t.Errorf("stream facts = %+v", d)
	}
	if d.TTFT == 0 || d.Duration == 0 {
		t.Errorf("ttft=%v duration=%v, want both measured", d.TTFT, d.Duration)
	}
	if d.UserAgent != "claude-cli/2.0" {
		t.Errorf("user agent = %q", d.UserAgent)
	}
}

// A request that never reaches a handler (auth rejection, panic) still gets a
// row — the detail is empty, not missing.
func TestRequestDetailAbsentStillLogs(t *testing.T) {
	drainRequestLog()
	h := testServer().RequestLog(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	entries := drainRequestLog()
	if len(entries) != 1 || entries[0].detail == nil {
		t.Fatalf("entries = %+v, want one with a detail", entries)
	}
}

// promptTime is how long the fake engines below read the prompt.
const promptTime = 60 * time.Millisecond

// afterPrompt is an engine's stream: opening comes at once, rest after the
// prompt has been read.
func afterPrompt(opening, rest string) io.ReadCloser {
	r, w := io.Pipe()
	go func() {
		io.WriteString(w, opening)
		time.Sleep(promptTime)
		io.WriteString(w, rest)
		w.Close()
	}()
	return r
}

// The time to the first token holds the reading of the prompt. An engine that
// opens its stream before it reads must not make a long prompt look like slow
// writing: tok/s is counted from the first token on.
func TestFirstTokenIsTheFirstOutput(t *testing.T) {
	const opening = `data: {"choices":[{"index":0,"delta":{"role":"assistant"}}]}` + "\n\n"
	msgs := []map[string]interface{}{{"role": "user", "content": "hi"}}
	for name, run := range map[string]func(w http.ResponseWriter, r *http.Request){
		"chat": func(w http.ResponseWriter, r *http.Request) {
			eng := &fakeEngine{stream: engine.NewSSEStream(afterPrompt(opening, helloStream))}
			testServer().streamCompletion(w, r, eng, nil, 42, "m", msgs, nil, nil)
		},
		"messages": func(w http.ResponseWriter, r *http.Request) {
			eng := &fakeEngine{stream: engine.NewSSEStream(afterPrompt(opening, helloStream))}
			testServer().streamMessages(w, r, eng, map[string]interface{}{"messages": msgs}, 42, "m", msgs, false, nil, nil, false)
		},
		"responses": func(w http.ResponseWriter, r *http.Request) {
			relaySSE(w, afterPrompt("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{}}\n\n",
				"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"Hi\"}\n\n"), reqlog.FromContext(r))
		},
		"completions": func(w http.ResponseWriter, r *http.Request) {
			relaySSE(w, afterPrompt(": keep-alive\n\ndata: {\"choices\":[{\"text\":\"\"}]}\n\n",
				"data: {\"choices\":[{\"text\":\"Hi\"}]}\n\ndata: [DONE]\n\n"), reqlog.FromContext(r))
		},
	} {
		t.Run(name, func(t *testing.T) {
			d, r := reqlog.New(httptest.NewRequest(http.MethodPost, "/", nil))
			run(httptest.NewRecorder(), r)
			if d.TTFT < promptTime {
				t.Errorf("first token after %v, want it after the prompt was read (%v)", d.TTFT, promptTime)
			}
		})
	}
}

// Other streams (audio, images) have output in shapes of their own: there the
// first frame counts. A stream that ends without output has no first token.
func TestFirstTokenOfOtherStreams(t *testing.T) {
	for body, want := range map[string]bool{
		"data: {\"type\":\"transcript.text.delta\",\"delta\":\"Hi\"}\n\n":                                   true,
		"data: {\"type\":\"image_generation.partial_image\"}\n\n":                                           true,
		"data: {\"type\":\"response.created\"}\n\ndata: {\"type\":\"response.failed\"}\n\ndata: [DONE]\n\n": false,
	} {
		d, _ := reqlog.New(httptest.NewRequest(http.MethodPost, "/", nil))
		relaySSE(httptest.NewRecorder(), strings.NewReader(body), d)
		if got := d.TTFT != 0; got != want {
			t.Errorf("%q: first token %v, want %v", body, got, want)
		}
	}
}
