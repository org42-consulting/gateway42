package web

import (
	"encoding/json"
	"gateway42/internal/engine"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeOMLXAdmin is an oMLX engine's management API: model status, Hugging
// Face search, a download that progresses over a few polls, delete, load and
// unload. Every call must carry the engine's API key.
type fakeOMLXAdmin struct {
	t     *testing.T
	mu    sync.Mutex
	calls []string
	polls int
	srv   *httptest.Server
	fail  string // a download error to report, if any
}

func newFakeOMLXAdmin(t *testing.T) *fakeOMLXAdmin {
	f := &fakeOMLXAdmin{t: t}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOMLXAdmin) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer sk-omlx-main" {
		w.WriteHeader(401)
		w.Write([]byte(`{"detail":"Invalid API key"}`))
		return
	}
	f.mu.Lock()
	f.calls = append(f.calls, r.Method+" "+r.URL.RequestURI())
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/v1/models":
		w.Write([]byte(`{"data":[{"id":"Qwen3-8B-4bit","size":4600000000},
			{"id":"gemma-3-12b","size":7000000000},
			{"id":"Draft-8B","size":1000000000}]}`))
	case r.URL.Path == "/v1/models/status":
		w.Write([]byte(`{"models":[{"id":"Qwen3-8B-4bit","loaded":true,"is_loading":false,"estimated_size":4600000000},
			{"id":"gemma-3-12b","loaded":false,"is_loading":true,"estimated_size":7000000000},
			{"id":"Draft-8B","loaded":false,"is_loading":false,"is_helper":true,"estimated_size":1000000000}]}`))
	case r.URL.Path == "/admin/api/hf/search":
		w.Write([]byte(`{"models":[{"repo_id":"mlx-community/Qwen3-8B-4bit","name":"mlx-community/Qwen3-8B-4bit","downloads":1234,"size":4600000000,"size_formatted":"4.6 GB"}],"total":1}`))
	case r.URL.Path == "/admin/api/hf/download" && r.Method == http.MethodPost:
		var body map[string]interface{}
		json.NewDecoder(r.Body).Decode(&body)
		if body["repo_id"] != "mlx-community/Qwen3-8B-4bit" {
			w.WriteHeader(400)
			w.Write([]byte(`{"detail":"unknown repo"}`))
			return
		}
		w.Write([]byte(`{"success":true,"task":{"task_id":"t1","status":"pending"}}`))
	case r.URL.Path == "/admin/api/hf/tasks":
		f.mu.Lock()
		f.polls++
		n := f.polls
		f.mu.Unlock()
		status, done := "downloading", int64(n)*1000
		if n >= 3 {
			status, done = "completed", 3000
		}
		if f.fail != "" && n >= 2 {
			status = "failed"
		}
		b, _ := json.Marshal(map[string]interface{}{"tasks": []interface{}{
			map[string]interface{}{"task_id": "other", "repo_id": "someone/other", "status": "downloading", "total_size": 1, "downloaded_size": 0},
			map[string]interface{}{"task_id": "t1", "repo_id": "mlx-community/Qwen3-8B-4bit", "status": status, "total_size": 3000, "downloaded_size": done, "error": f.fail},
			map[string]interface{}{"task_id": "old", "repo_id": "someone/finished", "status": "completed", "total_size": 5, "downloaded_size": 5},
		}})
		w.Write(b)
	case strings.HasPrefix(r.URL.Path, "/admin/api/hf/models/") && r.Method == http.MethodDelete:
		w.Write([]byte(`{"success":true}`))
	case strings.HasSuffix(r.URL.Path, "/load") || strings.HasSuffix(r.URL.Path, "/unload"):
		w.Write([]byte(`{"status":"ok"}`))
	default:
		w.WriteHeader(404)
	}
}

// callLog is the management calls the engine received; the probe refresh a
// successful action triggers in the background (GET /v1/models, and the
// GET /v1/models/status its oMLX helper filter rides along with) is left
// out.
func (f *fakeOMLXAdmin) callLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if c != "GET /v1/models" && c != "GET /v1/models/status" {
			out = append(out, c)
		}
	}
	return out
}

// withOMLXEngine installs one oMLX engine (ID 1) backed by f, with key.
func withOMLXEngine(t *testing.T, f *fakeOMLXAdmin, key string) *engine.OpenAICompatAdapter {
	t.Helper()
	ec := engine.Config{ID: 1, Name: "mac", Type: engine.TypeOMLX, BaseURL: f.srv.URL, APIKey: key}
	a := engine.NewAdapter(ec, 2)
	useEngines(t, []engine.Config{ec}, map[int]engine.Engine{1: a})
	return a
}

func adminGet(t *testing.T, target string) *http.Request {
	t.Helper()
	return requestWithSession(t, http.MethodGet, target, map[interface{}]interface{}{"admin": true, csrfSessionKey: testCSRF})
}

func TestOMLXModelStatusOverlay(t *testing.T) {
	f := newFakeOMLXAdmin(t)
	a := withOMLXEngine(t, f, "sk-omlx-main")
	got := engine.WithOMLXStatus(t.Context(), a, []engine.ModelDetail{{Name: "Qwen3-8B-4bit"}, {Name: "gemma-3-12b", Size: "7 GB"}, {Name: "unknown"}})
	if !got[0].Manageable || !got[0].Loaded || got[0].Size != "4.6 GB" {
		t.Errorf("loaded model = %+v", got[0])
	}
	if got[1].Loaded || !got[1].Loading || got[1].Size != "7 GB" {
		t.Errorf("loading model = %+v (listing size must win)", got[1])
	}
	if !got[2].Manageable || got[2].Loaded {
		t.Errorf("model without status = %+v", got[2])
	}
	// Status unavailable (wrong key): still manageable, nothing claimed.
	b := withOMLXEngine(t, f, "sk-wrong")
	got = engine.WithOMLXStatus(t.Context(), b, []engine.ModelDetail{{Name: "Qwen3-8B-4bit"}})
	if !got[0].Manageable || got[0].Loaded {
		t.Errorf("without status = %+v", got[0])
	}
}

// A helper (a speculative-decoding draft) is not a model a client can use:
// /v1/models lists it as ordinary, so the probe filters it out through
// /v1/models/status, keeping it out of the catalogue, the config exports and
// the route index alike.
func TestProbeLeavesHelpersOut(t *testing.T) {
	f := newFakeOMLXAdmin(t)
	ec := engine.Config{ID: 1, Name: "mac", Type: engine.TypeOMLX, BaseURL: f.srv.URL, APIKey: "sk-omlx-main"}
	a := engine.NewAdapter(ec, 2)
	withOMLXEngine(t, f, "sk-omlx-main")
	reg := useEngines(t, []engine.Config{ec}, map[int]engine.Engine{1: a})
	pd := reg.Probe(1, a)
	if !pd.Status {
		t.Fatal("engine not reachable")
	}
	for _, n := range pd.Models {
		if n == "Draft-8B" {
			t.Error("the helper Draft-8B is listed; the probe must leave helpers out")
		}
	}
	if len(pd.Models) != 2 {
		t.Errorf("models = %v, want the two non-helpers", pd.Models)
	}
}

func TestOMLXSearch(t *testing.T) {
	withSessionStore(t)
	f := newFakeOMLXAdmin(t)
	withOMLXEngine(t, f, "sk-omlx-main")
	rec := httptest.NewRecorder()
	testServer().handleOMLXSearch(rec, adminGet(t, "/admin/omlx-search?q=qwen3+8b"))
	var body struct {
		Results []engine.ModelDetail
		Error   string
	}
	json.Unmarshal(rec.Body.Bytes(), &body)
	if len(body.Results) != 1 || body.Results[0].Name != "mlx-community/Qwen3-8B-4bit" || body.Results[0].Size != "4.6 GB" || body.Results[0].Downloads != 1234 {
		t.Fatalf("search = %s", rec.Body.String())
	}
	if calls := f.callLog(); len(calls) != 1 || !strings.Contains(calls[0], "q=qwen3+8b") {
		t.Errorf("engine calls = %v", calls)
	}

	// A wrong key is explained, not passed on raw.
	withOMLXEngine(t, f, "sk-wrong")
	rec = httptest.NewRecorder()
	testServer().handleOMLXSearch(rec, adminGet(t, "/admin/omlx-search?q=x"))
	if !strings.Contains(rec.Body.String(), "check the engine's API key") {
		t.Errorf("401 answer = %s", rec.Body.String())
	}
	// Without an admin session, nothing.
	rec = httptest.NewRecorder()
	testServer().handleOMLXSearch(rec, httptest.NewRequest(http.MethodGet, "/admin/omlx-search?q=x", nil))
	if rec.Code != 401 {
		t.Errorf("unauthenticated search: %d", rec.Code)
	}
}

// TestOMLXSearchNamesMistypedEngine checks the case that bit a real install:
// an engine named "oMLX" saved with type OpenAI-Compatible. The error must
// name that engine and the fix, not just say no oMLX engine exists.
func TestOMLXSearchNamesMistypedEngine(t *testing.T) {
	withSessionStore(t)
	search := func() string {
		t.Helper()
		rec := httptest.NewRecorder()
		testServer().handleOMLXSearch(rec, adminGet(t, "/admin/omlx-search?q=qwen"))
		var body struct{ Error string }
		json.Unmarshal(rec.Body.Bytes(), &body)
		return body.Error
	}

	compat := engine.Config{ID: 1, Name: "oMLX", Type: engine.TypeOpenAICompat, BaseURL: "http://127.0.0.1:8000"}
	useEngines(t, []engine.Config{compat}, map[int]engine.Engine{})
	got := search()
	for _, want := range []string{`"oMLX"`, "OpenAI-Compatible", "change its type to oMLX"} {
		if !strings.Contains(got, want) {
			t.Errorf("error = %q, want it to contain %q", got, want)
		}
	}

	// No engines at all: the plain message stays.
	useEngines(t, nil, map[int]engine.Engine{})
	if got := search(); got != "No oMLX engine configured" {
		t.Errorf("no engines: error = %q", got)
	}
}

func TestOMLXDownloadStreamsProgress(t *testing.T) {
	withSessionStore(t)
	prev := omlxDownloadPoll
	omlxDownloadPoll = 5 * time.Millisecond
	t.Cleanup(func() { omlxDownloadPoll = prev })
	f := newFakeOMLXAdmin(t)
	withOMLXEngine(t, f, "sk-omlx-main")

	rec := httptest.NewRecorder()
	q := url.Values{"repo_id": {"mlx-community/Qwen3-8B-4bit"}, "_csrf": {testCSRF}}
	testServer().handleOMLXDownloadStream(rec, adminGet(t, "/admin/omlx-download-stream?"+q.Encode()))
	out := rec.Body.String()
	for _, want := range []string{
		`data: {"status":"Download started"}`,
		`data: {"completed":1000,"status":"downloading","total":3000}`,
		`data: {"completed":2000,"status":"downloading","total":3000}`,
		`data: {"completed":3000,"status":"success","total":3000}`,
		"data: [DONE]",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stream missing %s\n%s", want, out)
		}
	}
	if strings.Contains(out, `"task_id":"other"`) || strings.Count(out, `"total":1,`) > 0 {
		t.Errorf("another task's progress leaked into the stream:\n%s", out)
	}
	if calls := f.callLog(); calls[0] != "POST /admin/api/hf/download" {
		t.Errorf("first engine call = %v", calls)
	}
}

// TestOMLXDownloadFollowsExistingTask: after a page reload the page follows a
// download already running on oMLX by its task id; it must not start another.
func TestOMLXDownloadFollowsExistingTask(t *testing.T) {
	withSessionStore(t)
	prev := omlxDownloadPoll
	omlxDownloadPoll = 5 * time.Millisecond
	t.Cleanup(func() { omlxDownloadPoll = prev })
	f := newFakeOMLXAdmin(t)
	withOMLXEngine(t, f, "sk-omlx-main")

	rec := httptest.NewRecorder()
	q := url.Values{"task_id": {"t1"}, "_csrf": {testCSRF}}
	testServer().handleOMLXDownloadStream(rec, adminGet(t, "/admin/omlx-download-stream?"+q.Encode()))
	out := rec.Body.String()
	for _, want := range []string{`"status":"downloading","total":3000`, `"status":"success"`, "data: [DONE]"} {
		if !strings.Contains(out, want) {
			t.Errorf("stream missing %s\n%s", want, out)
		}
	}
	for _, c := range f.callLog() {
		if strings.HasPrefix(c, "POST /admin/api/hf/download") {
			t.Errorf("following a task started a new download: %v", f.callLog())
		}
	}
}

// TestOMLXDownloadFollowGoneTask: a task oMLX no longer lists (it restarted,
// say) ends the stream with a reason instead of polling for ever.
func TestOMLXDownloadFollowGoneTask(t *testing.T) {
	withSessionStore(t)
	prev := omlxDownloadPoll
	omlxDownloadPoll = 5 * time.Millisecond
	t.Cleanup(func() { omlxDownloadPoll = prev })
	f := newFakeOMLXAdmin(t)
	withOMLXEngine(t, f, "sk-omlx-main")
	rec := httptest.NewRecorder()
	q := url.Values{"task_id": {"ghost"}, "_csrf": {testCSRF}}
	testServer().handleOMLXDownloadStream(rec, adminGet(t, "/admin/omlx-download-stream?"+q.Encode()))
	if out := rec.Body.String(); !strings.Contains(out, "no longer lists") || !strings.HasSuffix(out, "data: [DONE]\n\n") {
		t.Errorf("gone task:\n%s", out)
	}
}

// TestOMLXDownloadsInProgress lists the downloads running on oMLX, so a
// reloaded Models tab can show them; finished ones are left out.
func TestOMLXDownloadsInProgress(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	f := newFakeOMLXAdmin(t)
	withOMLXEngine(t, f, "sk-omlx-main")
	_, r := oneServer(t)
	rec := serve(r, adminGet(t, "/admin/engines/1/downloads"))
	var got struct {
		Downloads []struct {
			TaskID    string `json:"task_id"`
			RepoID    string `json:"repo_id"`
			Status    string `json:"status"`
			Completed int64  `json:"completed"`
			Total     int64  `json:"total"`
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != 200 || err != nil {
		t.Fatalf("downloads: %d %s", rec.Code, rec.Body)
	}
	ids := map[string]string{}
	for _, d := range got.Downloads {
		ids[d.TaskID] = d.RepoID
	}
	if len(got.Downloads) != 2 || ids["t1"] != "mlx-community/Qwen3-8B-4bit" || ids["other"] != "someone/other" {
		t.Errorf("downloads = %+v", got.Downloads)
	}
}

func TestOMLXDownloadFailures(t *testing.T) {
	withSessionStore(t)
	prev := omlxDownloadPoll
	omlxDownloadPoll = 5 * time.Millisecond
	t.Cleanup(func() { omlxDownloadPoll = prev })
	f := newFakeOMLXAdmin(t)
	f.fail = "disk full"
	withOMLXEngine(t, f, "sk-omlx-main")

	run := func(repo string) string {
		rec := httptest.NewRecorder()
		q := url.Values{"repo_id": {repo}, "_csrf": {testCSRF}}
		testServer().handleOMLXDownloadStream(rec, adminGet(t, "/admin/omlx-download-stream?"+q.Encode()))
		return rec.Body.String()
	}
	if out := run("mlx-community/Qwen3-8B-4bit"); !strings.Contains(out, `"error":"disk full"`) || !strings.HasSuffix(out, "data: [DONE]\n\n") {
		t.Errorf("failed task:\n%s", out)
	}
	if out := run("nobody/nothing"); !strings.Contains(out, `"error":"unknown repo"`) {
		t.Errorf("refused start:\n%s", out)
	}
}

func TestOMLXModelActions(t *testing.T) {
	withSessionStore(t)
	f := newFakeOMLXAdmin(t)
	withOMLXEngine(t, f, "sk-omlx-main")
	for _, c := range []struct{ action, call string }{
		{"load", "POST /v1/models/Qwen3-8B-4bit/load"},
		{"unload", "POST /v1/models/Qwen3-8B-4bit/unload"},
		{"delete", "DELETE /admin/api/hf/models/Qwen3-8B-4bit"},
	} {
		rec := httptest.NewRecorder()
		testServer().handleOMLXModelAction(rec, adminPost(t, "/admin/omlx-model-action", url.Values{
			"_csrf": {testCSRF}, "model": {"Qwen3-8B-4bit"}, "engine_id": {"1"}, "action": {c.action},
		}))
		if rec.Code != http.StatusFound {
			t.Errorf("%s: status %d", c.action, rec.Code)
		}
		calls := f.callLog()
		if len(calls) == 0 || calls[len(calls)-1] != c.call {
			t.Errorf("%s: engine got %v, want %s", c.action, calls, c.call)
		}
	}
	n := len(f.callLog())
	for _, form := range []url.Values{
		{"model": {"x"}, "engine_id": {"1"}, "action": {"format-disk"}},
		{"model": {"x"}, "engine_id": {"99"}, "action": {"delete"}},
		{"model": {""}, "engine_id": {"1"}, "action": {"delete"}},
	} {
		form.Set("_csrf", testCSRF)
		testServer().handleOMLXModelAction(httptest.NewRecorder(), adminPost(t, "/admin/omlx-model-action", form))
	}
	if got := len(f.callLog()); got != n {
		t.Errorf("invalid actions reached the engine: %v", f.callLog()[n:])
	}
}
