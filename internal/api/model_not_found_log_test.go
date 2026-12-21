package api

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A request for a model no engine has is answered before any engine is picked.
// Both logs must still say which model was asked for: that name is what tells
// a mistyped or renamed model from an engine that lost it.
func TestUnknownModelIsNamedInTheLogs(t *testing.T) {
	withTestDB(t)
	withMaxMsgLen(t, 1024)
	const key = "sk-unknown-model"
	foSeedUser(t, "unknown-model-user", key, 1000)
	foSeedPair(t, "held-model")

	var logged bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	router := setupRouter()
	long := strings.Repeat("x", 5000)
	for _, c := range []struct{ path, body, model string }{
		{"/v1/chat/completions", `{"model":"gone-a","messages":[{"role":"user","content":"hi"}]}`, "gone-a"},
		{"/v1/messages", `{"model":"gone-b","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`, "gone-b"},
		{"/v1/embeddings", `{"model":"gone-c","input":"hi"}`, "gone-c"},
		{"/v1/completions", `{"model":"gone-d","prompt":"hi"}`, "gone-d"},
		{"/v1/completions", `{"model":"` + long + `","prompt":"hi"}`, long[:256]},
	} {
		drainRequestLog()
		logged.Reset()
		req := httptest.NewRequest(http.MethodPost, c.path, strings.NewReader(c.body))
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404: %.200s", c.path, rec.Code, rec.Body)
			continue
		}
		rows := drainRequestLog()
		if len(rows) != 1 || rows[0].detail == nil {
			t.Errorf("%s: %d request log rows, want 1 with detail", c.path, len(rows))
			continue
		}
		if got := rows[0].detail; got.ModelRequested != c.model || got.EngineName != "" {
			t.Errorf("%s: logged model %q, engine %q; want %q and no engine", c.path, got.ModelRequested, got.EngineName, c.model)
		}
		if !strings.Contains(logged.String(), "model="+c.model+" ") {
			t.Errorf("%s: gateway log does not name the model: %.300s", c.path, logged.String())
		}
	}
}
