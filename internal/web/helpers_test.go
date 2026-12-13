package web

import (
	"context"
	"database/sql"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"gateway42/internal/boxtls"
	"gateway42/internal/config"
	"gateway42/internal/engine"
	"gateway42/internal/httpx"
	"gateway42/internal/logging"
	"gateway42/internal/metrics"
	"gateway42/internal/store"

	"github.com/gorilla/mux"
	"github.com/gorilla/sessions"
)

// The state a test Server is built from. Tests change it directly and
// testServer picks the change up. No test in this package runs in parallel.
var (
	cfg        config.Config
	st         *store.Store
	db, dbRead *sql.DB
	engineReg  = engine.New(engine.Options{})
	syslogBuf  = logging.NewBuffer()

	// The repository root has the same templates/, static/ and images/
	// layout as the binary's embedded copies.
	repoFS     = os.DirFS("../..")
	templateFS = repoFS
	staticFS   = repoFS
	imageFS    = repoFS
	devDir     string

	// Shared by every test Server, as one process-wide value was: a session
	// issued by one request is read by the next, and the login guard's
	// lockout accumulates across attempts. withSessionStore sets the store;
	// nil keeps the Server's own.
	sessionStore *sessions.CookieStore
	adminLogin   = &loginGuard{}

	// tlsMgr is the certificate manager a test Server gets; nil means
	// HTTPS off, as in most tests. withTLS sets it.
	tlsMgr *boxtls.Manager

	// tmpls holds the parsed pages, set by initTemplates.
	tmpls map[string]*template.Template
)

// testServer builds the Server under test from the package's test state.
func testServer() *Server {
	ws := New(Options{
		Config:    cfg,
		Store:     st,
		Engines:   engineReg,
		Logs:      syslogBuf,
		Templates: templateFS,
		Static:    staticFS,
		Images:    imageFS,
		DevDir:    devDir,
		TLS:       tlsMgr,
	})
	if sessionStore != nil {
		ws.sessions = sessionStore
	}
	ws.login = adminLogin
	return ws
}

// initTemplates parses every page, as New does, into tmpls.
func initTemplates() { tmpls = testServer().tmpls }

// setupRouter is the console as main serves it: its assets and routes behind
// the shared chain's layers that act on non-/v1 requests (metrics, recovery,
// CSRF). The API's layers pass such requests through untouched.
func setupRouter() *mux.Router {
	ws := testServer()
	r := mux.NewRouter()
	ws.Assets(r)
	r.Use(
		metrics.Middleware,
		httpx.Recovery(func(r *http.Request) { metrics.Panics.WithLabelValues(metrics.PathBucket(r.URL.Path)).Inc() }),
		ws.CSRF,
	)
	ws.Routes(r)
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

// fakeEngine is an Engine whose probe answers are scripted. ListModels
// returns raw when set, otherwise one {"id": m} entry per models.
type fakeEngine struct {
	models []string
	raw    []map[string]interface{}
	*engine.Limiter
}

func (f *fakeEngine) Type() string          { return engine.TypeOpenAICompat }
func (f *fakeEngine) Name() string          { return "fake" }
func (f *fakeEngine) BaseURL() string       { return "http://fake" }
func (f *fakeEngine) Status() (bool, error) { return true, nil }
func (f *fakeEngine) ListModels() ([]map[string]interface{}, error) {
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
	return nil, nil
}

// breakReads closes the read pool, so every read through it fails the way a
// transient read error would.
func breakReads(t *testing.T) {
	t.Helper()
	if err := dbRead.Close(); err != nil {
		t.Fatalf("close reader: %v", err)
	}
}
