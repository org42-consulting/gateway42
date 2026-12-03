package main

import (
	"context"
	"database/sql"
	"gateway42/internal/api"
	"gateway42/internal/engine"
	"gateway42/internal/reqlog"
	"gateway42/internal/store"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
)

// panicOn returns a handler that panics after running setup, which lets each
// test put the response into a particular state first.
func panicOn(setup func(http.ResponseWriter)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if setup != nil {
			setup(w)
		}
		panic("boom")
	})
}

// db and dbRead are the test database's writer and reader pools, set by
// withTestDB, for tests that seed or inspect rows with SQL the store has no
// method for.
var db, dbRead *sql.DB

// withTestDB opens a fresh database in a temp directory for the duration of a
// test and installs it as the gateway's store. main() normally does this;
// tests never run main.
func withTestDB(t *testing.T) {
	t.Helper()
	prevSt, prevDB, prevRead, prevPath := st, db, dbRead, cfg.DBPath
	cfg.DBPath = filepath.Join(t.TempDir(), "gateway.db")
	s, err := store.Open(store.Options{DBPath: cfg.DBPath, MaxMsgLen: cfg.MaxMsgLen})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st, db, dbRead = s, s.DB(), s.ReadDB()
	t.Cleanup(func() {
		_ = s.Close()
		st, db, dbRead, cfg.DBPath = prevSt, prevDB, prevRead, prevPath
	})
	// A registry backed by the new database, so engine edits made through
	// the admin handlers persist to it.
	useEngines(t, nil, nil)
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

// auditCapture stands in for the store as the audit log under test, so a test
// can read back exactly what a handler logged.
type auditCapture struct {
	mu           sync.Mutex
	interactions []interactionLogEntry
	requests     []requestLogEntry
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

// Tests that never call useEngines still route through engineReg: give them
// an empty registry rather than a nil one.
func init() {
	engineReg = engine.New(engine.Options{})
	refreshAPI()
}

// refreshAPI rebuilds the API server from the current test state (cfg, st,
// engineReg), with the audit capture as its audit log. main builds it once;
// tests swap the store and the engines, and the server must follow.
func refreshAPI() {
	apiSrv = api.New(api.Options{Config: cfg, Store: st, Engines: engineReg, Audit: testAudit})
}

// useEngines installs a fresh engine registry holding configs and adapters for
// the duration of a test. It is backed by the test database when withTestDB
// ran first. Being fresh, its probe cache and route index start empty, so no
// test sees another's probes.
func useEngines(t *testing.T, configs []engine.Config, adapters map[int]engine.Engine) *engine.Registry {
	t.Helper()
	opts := engine.Options{Concurrency: cfg.UpstreamConcurrency, UpstreamTimeoutSec: cfg.UpstreamTimeoutSec}
	if st != nil {
		opts.Settings = st
	}
	reg := engine.New(opts)
	reg.SetEngines(configs, adapters)
	prev, prevAPI := engineReg, apiSrv
	engineReg = reg
	refreshAPI()
	t.Cleanup(func() { engineReg, apiSrv = prev, prevAPI })
	return reg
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
