package main

import (
	"database/sql"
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
	prevCache := engineCachePtr.Load()
	t.Cleanup(func() { engineCachePtr.Store(prevCache) })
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

func init() { auditLog = testAudit }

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
