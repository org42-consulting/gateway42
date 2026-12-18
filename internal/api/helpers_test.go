package api

import (
	"context"
	"database/sql"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gateway42/internal/config"
	"gateway42/internal/engine"
	"gateway42/internal/httpx"
	"gateway42/internal/metrics"
	"gateway42/internal/ratelimit"
	"gateway42/internal/reqlog"
	"gateway42/internal/store"

	"github.com/gorilla/mux"
)

// The state a test Server is built from. Tests change it directly — cfg
// fields, the store, the engines — and testServer picks the change up. No
// test in this package runs in parallel.
var (
	cfg        config.Config
	st         *store.Store
	db, dbRead *sql.DB
	engineReg  = engine.New(engine.Options{})

	// Shared by every test Server, as the process-wide limiter was: a test
	// that sends several requests must see its bucket drain.
	testLimiter ratelimit.RateLimiter = ratelimit.NewTokenBucketLimiter()
)

// testServer builds the Server under test from the package's test state.
// Building one per use means a test that changes cfg midway sees the change.
func testServer() *Server {
	return New(Options{Config: cfg, Store: st, Engines: engineReg, Audit: testAudit, Limiter: testLimiter})
}

// setupRouter is the API as main serves it: the same middleware layers in
// the same order, minus the admin console's CSRF layer, which never applies
// to /v1 (csrfProtected exempts it).
func setupRouter() *mux.Router {
	srv := testServer()
	r := mux.NewRouter()
	r.PathPrefix("/v1/").Methods("OPTIONS").HandlerFunc(HandleCorsPreflight)
	r.Use(
		metrics.Middleware,
		httpx.Recovery(func(r *http.Request) { metrics.Panics.WithLabelValues(metrics.PathBucket(r.URL.Path)).Inc() }),
		CORS,
		srv.Auth,
		srv.RateLimit,
		srv.RequestLog,
	)
	r.HandleFunc("/health", HandleHealth).Methods("GET")
	srv.Routes(r)
	return r
}

// withTestDB opens a fresh database in a temp directory for the duration of a
// test, with an engine registry backed by it.
func withTestDB(t *testing.T) {
	t.Helper()
	prevSt, prevDB, prevRead := st, db, dbRead
	s, err := store.Open(store.Options{DBPath: filepath.Join(t.TempDir(), "gateway.db"), MaxMsgLen: cfg.MaxMsgLen})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st, db, dbRead = s, s.DB(), s.ReadDB()
	t.Cleanup(func() {
		_ = s.Close()
		st, db, dbRead = prevSt, prevDB, prevRead
	})
	useEngines(t, nil, nil)
}

// breakReads closes the read pool, so every read through it fails the way a
// transient read error would.
func breakReads(t *testing.T) {
	t.Helper()
	if err := dbRead.Close(); err != nil {
		t.Fatalf("close reader: %v", err)
	}
}

// useEngines installs a fresh engine registry holding configs and adapters for
// the duration of a test; its probe cache and route index start empty.
func useEngines(t *testing.T, configs []engine.Config, adapters map[int]engine.Engine) *engine.Registry {
	t.Helper()
	opts := engine.Options{Concurrency: cfg.UpstreamConcurrency, UpstreamTimeoutSec: cfg.UpstreamTimeoutSec}
	if st != nil {
		opts.Settings = st
	}
	reg := engine.New(opts)
	reg.SetEngines(configs, adapters)
	prev := engineReg
	engineReg = reg
	t.Cleanup(func() { engineReg = prev })
	return reg
}

// interactionLogEntry and requestLogEntry are the rows the audit capture
// records: what the handlers handed to the audit log.
type interactionLogEntry struct {
	userID   int
	model    string
	prompt   interface{}
	response interface{}
}

type requestLogEntry struct {
	method, path, clientIP, userName string
	status                           int
	detail                           *reqlog.Detail
}

// auditCapture is the test Server's AuditLogger, so a test can read back
// exactly what a handler logged.
type auditCapture struct {
	mu           sync.Mutex
	interactions []interactionLogEntry
	requests     []requestLogEntry
	rateLimited  []string // the clients the rate limit turned away, in order
}

func (c *auditCapture) CountRateLimited(client string, _ time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rateLimited = append(c.rateLimited, client)
}

// drainRateLimited empties the captured refusals and returns them.
func drainRateLimited() []string {
	testAudit.mu.Lock()
	defer testAudit.mu.Unlock()
	out := testAudit.rateLimited
	testAudit.rateLimited = nil
	return out
}

func (c *auditCapture) LogInteraction(userID int, prompt, response interface{}, model string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.interactions = append(c.interactions, interactionLogEntry{userID, model, prompt, response})
}

func (c *auditCapture) InsertRequestLog(method, path, clientIP, userName string, status int, detail *reqlog.Detail) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests = append(c.requests, requestLogEntry{method, path, clientIP, userName, status, detail})
}

var testAudit = &auditCapture{}

// drainRequestLog empties the captured request log and returns what was in it.
func drainRequestLog() []requestLogEntry {
	testAudit.mu.Lock()
	defer testAudit.mu.Unlock()
	out := testAudit.requests
	testAudit.requests = nil
	return out
}

// drainInteractionLog empties the captured interaction log and returns it.
func drainInteractionLog() []interactionLogEntry {
	testAudit.mu.Lock()
	defer testAudit.mu.Unlock()
	out := testAudit.interactions
	testAudit.interactions = nil
	return out
}

// fakeEngine is an Engine whose probe answers are scripted. ListModels
// returns raw when set, otherwise one {"id": m} entry per models; it blocks
// on gate, when set, so a test can hold a probe in flight.
type fakeEngine struct {
	models []string
	raw    []map[string]interface{}
	gate   chan struct{}
	stream engine.ChatStream
	*engine.Limiter
}

func (f *fakeEngine) Type() string          { return engine.TypeOpenAICompat }
func (f *fakeEngine) Name() string          { return "fake" }
func (f *fakeEngine) BaseURL() string       { return "http://fake" }
func (f *fakeEngine) Status() (bool, error) { return true, nil }
func (f *fakeEngine) ListModels() ([]map[string]interface{}, error) {
	if f.gate != nil {
		<-f.gate
	}
	if f.raw != nil {
		return f.raw, nil
	}
	out := make([]map[string]interface{}, 0, len(f.models))
	for _, m := range f.models {
		out = append(out, map[string]interface{}{"id": m})
	}
	return out, nil
}
func (f *fakeEngine) Chat(context.Context, map[string]interface{}) (map[string]interface{}, error) {
	return nil, nil
}
func (f *fakeEngine) StreamChat(context.Context, map[string]interface{}) (engine.ChatStream, error) {
	return f.stream, nil
}
