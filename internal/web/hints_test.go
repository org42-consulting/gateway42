package web

import (
	"context"
	"errors"
	"fmt"
	"gateway42/internal/engine"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestErrorHintClassifies(t *testing.T) {
	for _, c := range []struct{ msg, want string }{
		{"http 500: Metal: out of memory allocating 12 GiB", "out of memory"},
		{"RuntimeError: [metal::malloc] Failed to allocate 4096 bytes", "out of memory"},
		{"http 400: This model's maximum context length is 8192 tokens", "context window"},
		{"http 400: prompt is too long for the context window", "context window"},
		{"http 404: model not found", "no model with that name"},
		{"http 404: model 'x' not found", "no model with that name"},
		{"http 404: unknown model 'foo'", "no model with that name"},
		{"Post \"http://127.0.0.1:8000/v1/models/a/load\": context deadline exceeded", "too long"},
		{"Client.Timeout exceeded while awaiting headers", "too long"},
		{"dial tcp 127.0.0.1:8000: connect: connection refused", "whether it runs"},
		{"dial tcp 10.0.0.5:8000: i/o timeout", "whether it runs"}, // a dial that times out is unreachable, not slow
		{"http 503: service unavailable", "log"},
	} {
		if got := errorHint(c.msg); got == "" || !strings.Contains(got, c.want) {
			t.Errorf("errorHint(%q) = %q, want it to contain %q", c.msg, got, c.want)
		}
	}
}

// An error nobody recognises gets no hint, rather than a confident wrong one.
func TestUnknownErrorGetsNoHint(t *testing.T) {
	for _, msg := range []string{"", "something went wrong", "http 400: temperature must be between 0 and 2",
		"the room was too warm", "http 404: route not found", "http 401: Invalid API key"} {
		if h := errorHint(msg); h != "" {
			t.Errorf("errorHint(%q) = %q, want none", msg, h)
		}
	}
}

func TestErrMessageAppendsTheHintOnce(t *testing.T) {
	up := func(status int, msg string) error { return &engine.UpstreamStatusError{Status: status, Message: msg} }
	for _, c := range []struct {
		err        error
		want       string
		hintedOnce string
	}{
		{up(500, "boom"), "boom. oMLX failed on its side", "failed on its side"},
		{up(503, ""), "oMLX returned 503. oMLX failed on its side", "failed on its side"},
		{errors.New("dial tcp 127.0.0.1:8000: connect: connection refused"), "Could not reach oMLX: dial tcp 127.0.0.1:8000: connect: connection refused. See at the top of the page whether it runs", "whether it runs"},
		{fmt.Errorf("ask: %w", context.DeadlineExceeded), "Could not reach oMLX: ask: context deadline exceeded. The request took too long", "too long"},
	} {
		got := omlxErrMessage(c.err)
		if !strings.HasPrefix(got, c.want) || strings.Count(got, c.hintedOnce) != 1 || !strings.HasSuffix(got, ".") {
			t.Errorf("message = %q, want it to start with %q", got, c.want)
		}
	}
	// These already say what to do, or nothing more is known.
	for _, err := range []error{up(401, "bad key"),
		up(507, "Cannot load a: projected memory 60 GB would exceed the memory ceiling. Lower the context or unload another model."),
		up(400, "temperature must be between 0 and 2")} {
		if got, plain := omlxErrMessage(err), omlxErrText(err); got != plain {
			t.Errorf("message = %q, want no hint after %q", got, plain)
		}
	}
}

// What oMLX says about a search or a download is about Hugging Face, so advice
// about oMLX or a model is wrong there. That oMLX cannot be reached is not.
func TestHuggingFaceErrorsGetNoAdviceAboutModels(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	const slow = "HuggingFace API request timed out. The service may be temporarily unavailable."
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(504)
		fmt.Fprintf(w, `{"detail":%q}`, slow)
	}))
	defer srv.Close()
	withLiveEngines(t, srv)
	for _, path := range []string{"/admin/omlx-search?q=qwen", "/admin/omlx-download-stream?repo_id=a/b&_csrf=" + testCSRF} {
		body := serveEngines(t, adminGet(t, path)).Body.String()
		if !strings.Contains(body, slow+`"`) {
			t.Errorf("%s: %s, want the error as oMLX words it", path, body)
		}
	}
	srv.Close()
	if body := serveEngines(t, adminGet(t, "/admin/omlx-search?q=qwen")).Body.String(); !strings.Contains(body, "See at the top of the page whether it runs") {
		t.Errorf("oMLX down: %s", body)
	}
}

func TestFailedLoadCarriesAHint(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	m := newModelsOMLX(t)
	m.loadFail = "ran out of GPU memory: failed to allocate 12 GB"
	withModelsEngine(t, m)
	ws, r := oneServer(t)
	if rec := serve(r, modelAction(t, "alpha", "load")); rec.Code != 202 {
		t.Fatalf("load: %d %s", rec.Code, rec.Body)
	}
	for range 200 {
		if len(ws.loads.Errors(1)) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	got := plain(between(serve(r, adminGet(t, "/admin/engines/1/models")).Body.String(), `data-model="alpha"`, "</li>"))
	if !strings.Contains(got, "Load failed: ran out of GPU memory: failed to allocate 12 GB. The Mac is out of memory for models:") || strings.Count(got, "out of memory for models") != 1 {
		t.Errorf("row = %s", got)
	}
}

// logOf serves an engine whose server log holds lines.
func logOf(t *testing.T, lines ...string) func(query string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "server.log")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var up atomic.Bool
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, path)
	return func(query string) string {
		return serve(r, adminGet(t, "/admin/engines/1/service/log?"+query)).Body.String()
	}
}

func TestServiceLogGrouped(t *testing.T) {
	var lines []string
	for i := range 80 {
		lines = append(lines, fmt.Sprintf("2026-12-03 18:%02d:%02d,001 - omlx.server - WARNING - GET /v1/models → 401: API key required", i/60, i%60))
	}
	lines = append(lines, "2026-12-03 19:00:00,001 - omlx.engine - ERROR - load failed for a", "2026-12-03 19:00:01,001 - omlx.server - INFO - all fine")
	get := logOf(t, lines...)
	body := get("group=1&level=warning")
	got := plain(body)
	for _, want := range []string{"80 × WARNING omlx.server 2026-12-03 18:00:00 – 18:01:19 GET /v1/models → 401: API key required", "without a valid key", "1 × ERROR omlx.engine 2026-12-03 19:00:00 load failed for a"} {
		if !strings.Contains(got, want) {
			t.Errorf("groups lack %q in: %s", want, got)
		}
	}
	if strings.Contains(got, "all fine") || strings.Contains(body, "svc-log-box") {
		t.Errorf("groups = %s", got)
	}
	// The level list goes on counting entries.
	if !strings.Contains(got, "Warnings and up81") || !strings.Contains(got, "Errors1") {
		t.Errorf("level counts = %s", got)
	}
	if got := plain(logOf(t, "2026-12-03 19:00:01,001 - omlx.server - INFO - all fine")("group=1&level=warning")); !strings.Contains(got, "No entries match.") {
		t.Errorf("no problems: %s", got)
	}
}

func TestLogGroupsAreMasked(t *testing.T) {
	body := logOf(t,
		"2026-12-03 18:00:00,001 - omlx.server - WARNING - rejected key omlx-0123456789abcdef0123456789abcdef",
		"2026-12-03 18:00:01,001 - omlx.server - WARNING - rejected key omlx-fedcba98765432100123456789abcdef")("group=1&level=warning")
	if got := plain(body); !strings.Contains(got, "2 × WARNING") || !strings.Contains(got, "rejected key omlx-••••") || strings.Contains(got, "0123") || strings.Contains(got, "fedc") {
		t.Errorf("groups = %s", got)
	}
}
