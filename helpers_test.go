package main

import (
	"net/http"
	"sync"
	"time"

	"gateway42/internal/api"
	"gateway42/internal/reqlog"
	"gateway42/internal/web"
)

// The servers the middleware-chain tests run through: an API whose audit log
// is the capture below, and a console over the binary's own embedded assets.
var (
	apiSrv = api.New(api.Options{Audit: testAudit})
	webSrv = web.New(web.Options{Templates: templateFS, Static: staticFS, Images: imageFS})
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

// auditCapture stands in for the store as the API server's audit log, so a test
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

// CountRateLimited is not read by this package's tests (internal/api pins it).
func (c *auditCapture) CountRateLimited(string, time.Time) {}

var testAudit = &auditCapture{}

// drainRequestLog empties the captured request log and returns what was in it.
func drainRequestLog() []requestLogEntry {
	testAudit.mu.Lock()
	defer testAudit.mu.Unlock()
	out := testAudit.requests
	testAudit.requests = nil
	return out
}
