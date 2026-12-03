package web

import (
	"gateway42/internal/engine"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// OpenAI-compatible servers document their base URL with the /v1 on it —
// oMLX, LM Studio and vLLM all say "http://host:port/v1", and so do the
// OpenAI SDKs. The adapter appends /v1/... itself, so a base URL entered that
// way used to produce /v1/v1/models: a 404, an INACTIVE engine, and a 502 on
// every completion.

// An engine that answers with an error status is reachable but refusing, and
// the admin needs the status to tell a wrong API key (401) from a wrong path
// (404). "not responding" said neither.
func TestEngineTestReportsUpstreamStatus(t *testing.T) {
	withSessionStore(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"invalid api key"}`, http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)

	ec := engine.Config{ID: 1, Name: "oMLX", Type: engine.TypeOpenAICompat, BaseURL: srv.URL + "/v1"}
	useEngines(t, []engine.Config{ec}, map[int]engine.Engine{1: engine.NewAdapter(ec, 0)})

	rr := httptest.NewRecorder()
	testServer().handleEngineTest(rr, requestWithSession(t, http.MethodGet, "/admin/engine-test",
		map[interface{}]interface{}{"admin": true}))

	if f := flashesFrom(t, rr); !strings.Contains(f, "401") {
		t.Errorf("flash = %q, want the upstream 401 named", f)
	}
}

// Test Connectivity sits in the add form, so an admin who fills the form in
// and clicks it before Add Engine reasonably expects the typed values to be
// tested. They are not — only saved engines are — and the message has to say
// what to do instead of just "No engines configured".
func TestEngineTestWithNothingSavedSaysToAddFirst(t *testing.T) {
	withSessionStore(t)
	useEngines(t, nil, nil)

	rr := httptest.NewRecorder()
	testServer().handleEngineTest(rr, requestWithSession(t, http.MethodGet, "/admin/engine-test",
		map[interface{}]interface{}{"admin": true}))

	if f := flashesFrom(t, rr); !strings.Contains(f, "Add Engine") {
		t.Errorf("flash = %q, want it to point the admin at Add Engine", f)
	}
}
