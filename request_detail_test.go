package main

import (
	"gateway42/internal/reqlog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The request log used to answer "who called what when". These pin the detail
// columns: the routing, timing and token facts handlers now hand to the log,
// the correlation header the client sees, and the migration that gives an
// existing database the new shape.

func TestRequestDetailFlowsToLogEntry(t *testing.T) {
	drainRequestLog()

	// A handler standing in for the real path: route, stream a first token,
	// record usage.
	h := requestLoggingMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	h := requestLoggingMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	entries := drainRequestLog()
	if len(entries) != 1 || entries[0].detail == nil {
		t.Fatalf("entries = %+v, want one with a detail", entries)
	}
}
