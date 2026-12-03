package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"gateway42/internal/api"
	"gateway42/internal/config"
	"gateway42/internal/engine"
	"gateway42/internal/httpx"
	"gateway42/internal/logging"
	"gateway42/internal/metrics"
	"gateway42/internal/store"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/gorilla/mux"
	"github.com/gorilla/sessions"
	_ "modernc.org/sqlite"
)

// ─────────────────────────────── Embedded assets ───────────────────────────────

//go:embed templates
var templateFS embed.FS

//go:embed images
var imageFS embed.FS

// staticFS holds the stylesheet every page links. It is served from the
// binary like the templates, so a page can never be paired with a stale or
// missing stylesheet from disk.
//
//go:embed static
var staticFS embed.FS

// Template data structs

// ─────────────────────────────── Configuration ─────────────────────────────────

var cfg config.Config

// ─────────────────────────────── Types ─────────────────────────────────────────

// FlashMsg represents a flash message for UI notifications
type FlashMsg struct {
	Category string `json:"c"`
	Message  string `json:"m"`
}

// ─── Template data structs ────────────────────────────────────────────────────

// BaseData holds common data for all templates
type BaseData struct {
	Flashes     []FlashMsg
	CurrentPath string
	CSRFToken   string
	NavEngines  []engine.NavEngine // sidebar engine box; nil when not an admin session
}

// LoginData holds data for the standalone login page. It carries BaseData for
// the CSRF token alone — login.html does not extend base.html, so CurrentPath
// and the nav it drives go unused there.
type LoginData struct {
	BaseData
}

// DashboardData holds data for the dashboard page
type DashboardData struct {
	BaseData
	Users        []store.User
	Engines      []engine.Config
	EngineURLs   map[string]string   // engineID → "host:port"
	EngineStatus map[string]bool     // engineID → reachable
	EngineModels map[string][]string // engineID → model names
	// QuotaRows feeds the token-quota panel: one row per user with a positive
	// daily token quota. It is nil — not an empty slice — for a fleet with no
	// quotas set, which is what the template's {{if .QuotaRows}} tests to hide
	// the whole panel. Populated by buildQuotaRows in the admin handler.
	QuotaRows []QuotaRow
	// Usage is nil when the aggregate could not be read. The rest of the page
	// still renders: a usage query failing should not blank a dashboard whose
	// only other job is telling the operator whether engines are up.
	Usage *UsagePanel
	// Summary feeds the header: the lede and the key-figure tiles. Built from
	// the fields above by buildDashboardSummary (dashboard_summary.go).
	Summary DashboardSummary
}

// SettingsData holds data for the settings page
type SettingsData struct {
	BaseData
	Engines            []engine.Config
	EngineURLs         map[string]string
	EngineStatus       map[string]bool
	EngineModelDetails map[string][]engine.ModelDetail // engineID → model details
	SearchResults      []engine.ModelDetail
}

// LogsData holds data for the logs page
type LogsData struct {
	BaseData
	Search string
}

// HelpData holds data for the help page
type HelpData struct {
	BaseData
}

// ConfirmDeleteData holds data for the delete confirmation page
type ConfirmDeleteData struct {
	BaseData
	UID int
}

// APIKeyData holds data for the one-time page that shows a freshly issued key
type APIKeyData struct {
	BaseData
	Heading string
	Name    string
	APIKey  string
}

// ─────────────────────────────── Global vars ───────────────────────────────────

// Global variables. Transitional: each moves into the component that owns it.
var (
	st           *store.Store
	engineReg    *engine.Registry
	apiSrv       *api.Server
	sessionStore *sessions.CookieStore
	syslogBuf    *logging.Buffer
	tmpls        map[string]*template.Template
)

// ─────────────────────────────── Syslog buffer ────────────────────────────────

// DB, user/admin queries, rate limiter, and auth helpers live in db.go and auth.go.

// ─────────────────────────────── Session / flash ───────────────────────────────

const sessionName = "gw42_session"

func getSession(r *http.Request) *sessions.Session {
	sess, _ := sessionStore.Get(r, sessionName)
	return sess
}

func isAdminSession(r *http.Request) bool {
	sess := getSession(r)
	v, _ := sess.Values["admin"].(bool)
	return v
}

// newBaseData assembles the fields every rendered page needs. Going through one
// constructor is what guarantees a CSRF token reaches every template — a page
// that built BaseData by hand would render forms that the middleware then
// rejects. It consumes flashes, so call it exactly once per response.
func newBaseData(w http.ResponseWriter, r *http.Request) BaseData {
	bd := BaseData{
		Flashes:     consumeFlashes(w, r, getSession(r)),
		CurrentPath: r.URL.Path,
		CSRFToken:   csrfToken(w, r),
	}
	// Admin pages only: the login page must not be a way for anonymous
	// visitors to trigger probes against the upstream engines.
	if isAdminSession(r) {
		bd.NavEngines = engineReg.NavEngines()
	}
	return bd
}

func addFlash(w http.ResponseWriter, r *http.Request, category, message string) {
	sess := getSession(r)
	var flashes []FlashMsg
	if raw, ok := sess.Values["flashes"].(string); ok && raw != "" {
		if err := json.Unmarshal([]byte(raw), &flashes); err != nil {
			// A half-decoded slice would get the new message appended to it and
			// re-encoded, making the corruption permanent. Drop the queue and
			// keep the message the caller actually cares about.
			slog.Warn("discarding unreadable flash queue", "err", err)
			flashes = nil
		}
	}
	flashes = append(flashes, FlashMsg{category, message})
	b, _ := json.Marshal(flashes)
	sess.Values["flashes"] = string(b)
	_ = saveSession(w, r, sess)
}

func consumeFlashes(w http.ResponseWriter, r *http.Request, sess *sessions.Session) []FlashMsg {
	raw, ok := sess.Values["flashes"].(string)
	if !ok || raw == "" {
		return nil
	}
	var flashes []FlashMsg
	if err := json.Unmarshal([]byte(raw), &flashes); err != nil {
		slog.Warn("discarding unreadable flash queue", "err", err)
		flashes = nil
	}
	// Clear the queue even when the decode failed, so a corrupt value cannot
	// re-log a warning on every subsequent page render.
	sess.Values["flashes"] = ""
	_ = saveSession(w, r, sess)
	return flashes
}

// ── Engine helpers ─────────────────────────────────────────────────────────────

// getEngineURLs returns a map of engineID → "host:port" for all configured engines.
func getEngineURLs(engines []engine.Config) map[string]string {
	urls := make(map[string]string)
	for _, e := range engines {
		urls[fmt.Sprintf("%d", e.ID)] = engineEndpoint(e)
	}
	return urls
}

// engineEndpoint returns the full endpoint for an engine config.
func engineEndpoint(cfg engine.Config) string {
	host := cfg.BaseURL
	if !strings.HasPrefix(host, "http://") && !strings.HasPrefix(host, "https://") {
		host = "http://" + host
	}
	return strings.TrimRight(host, "/")
}

// ─────────────────────────────── Templates ────────────────────────────────────

// devDir, when GW42_DEV_DIR names a checkout, makes the console read its
// templates and static files from that directory instead of the binary, and
// re-parse a page's templates on every request: an edit shows on the next
// browser reload, with no rebuild. Development only; production leaves it unset.
var devDir = os.Getenv("GW42_DEV_DIR")

var templateFuncs = template.FuncMap{
	"hasPrefix": strings.HasPrefix,
	"humanNum":  humanNum,
}

// pageTemplates is every page rendered inside base.html; login is standalone.
var pageTemplates = []string{"dashboard", "settings", "logs", "help", "confirm_delete", "api_key"}

// assetFS returns the tree holding templates/ and static/: the checkout on
// disk in dev mode, else the copy embedded in the binary.
func assetFS(embedded fs.FS) fs.FS {
	if devDir != "" {
		return os.DirFS(devDir)
	}
	return embedded
}

// parsePage parses one page's templates from fsys.
func parsePage(fsys fs.FS, page string) (*template.Template, error) {
	files := []string{"templates/base.html", "templates/" + page + ".html"}
	if page == "login" {
		files = files[1:]
	}
	return template.New("").Funcs(templateFuncs).ParseFS(fsys, files...)
}

func initTemplates() {
	tmpls = make(map[string]*template.Template)
	for _, page := range append([]string{"login"}, pageTemplates...) {
		tmpls[page] = template.Must(parsePage(assetFS(templateFS), page))
	}
}

func renderPage(w http.ResponseWriter, page string, data interface{}) {
	t, ok := tmpls[page]
	if !ok {
		http.Error(w, "template not found: "+page, 500)
		return
	}
	if devDir != "" {
		// Fresh parse into a local, so the shared map is never written
		// while other requests read it. A syntax error shows in the page.
		fresh, err := parsePage(assetFS(templateFS), page)
		if err != nil {
			http.Error(w, "template parse error: "+err.Error(), 500)
			return
		}
		t = fresh
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var name string
	if page == "login" {
		name = "login.html"
	} else {
		name = "base.html"
	}
	if err := t.ExecuteTemplate(w, name, data); err != nil {
		slog.Error("template error", "page", page, "err", err)
	}
}

// ─────────────────────────────── Background tasks ─────────────────────────────

func startBackgroundTasks() {
	// One-shot: drain the legacy DB-backed rate-limit table left over from
	// prior versions. The new limiter is in-memory.
	st.TruncateLegacyRateLimitTable()

	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			apiSrv.SweepIdleLimiters()
		}
	}()

	if cfg.LogRetentionDays > 0 {
		go func() {
			// Prune once at startup so a gateway that is restarted more often
			// than the interval still enforces retention, then hourly. Hourly
			// rather than daily keeps each sweep small: a day's backlog would
			// exceed the batch cap and spill to the next run anyway.
			runLogPrune()
			ticker := time.NewTicker(1 * time.Hour)
			defer ticker.Stop()
			for range ticker.C {
				runLogPrune()
			}
		}()
	}

	// SQLite maintenance: PRAGMA optimize on every run, VACUUM only when the
	// freelist has grown past its threshold. Once shortly after startup —
	// cheap, since VACUUM is conditional and a file left bloated by churn
	// should shrink without waiting a day — then on the 24h ticker.
	go func() {
		st.RunMaintenance()
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			st.RunMaintenance()
		}
	}()
}

// runLogPrune executes one retention sweep and logs the outcome. Failure is
// not fatal: the next tick retries, and serving traffic matters more than
// reclaiming disk.
func runLogPrune() {
	logs, requests, err := st.PruneLogs()
	if err != nil {
		slog.Error("log prune", "err", err)
		return
	}
	if logs > 0 || requests > 0 {
		slog.Info("log prune", "interaction_rows", logs, "request_rows", requests,
			"retention_days", cfg.LogRetentionDays)
	}
}

// ─────────────────────────────── CORS ─────────────────────────────────────────

// ─────────────────────────────── Request logging ──────────────────────────────

// ─────────────────────────────── Router ───────────────────────────────────────

func setupRouter() *mux.Router {
	r := mux.NewRouter()

	// Static images
	imgSub, _ := fs.Sub(imageFS, "images")
	r.PathPrefix("/images/").Handler(
		http.StripPrefix("/images/", http.FileServer(http.FS(imgSub))),
	)

	// Stylesheet. Public, like the images: the login page needs it before
	// there is a session.
	staticSub, _ := fs.Sub(assetFS(staticFS), "static")
	staticHandler := http.StripPrefix("/static/", http.FileServer(http.FS(staticSub)))
	if devDir != "" {
		// Make the browser re-fetch CSS/JS on every reload while editing.
		inner := staticHandler
		staticHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			inner.ServeHTTP(w, r)
		})
	}
	r.PathPrefix("/static/").Handler(staticHandler)

	// CORS preflight
	r.PathPrefix("/v1/").Methods("OPTIONS").HandlerFunc(api.HandleCorsPreflight)

	r.Use(middlewareChain()...)

	// Public
	r.HandleFunc("/", handleIndex).Methods("GET")
	r.HandleFunc("/health", api.HandleHealth).Methods("GET")
	r.HandleFunc("/admin", handleAdminLogin).Methods("POST")
	r.HandleFunc("/logout", handleLogout).Methods("POST")

	// Admin UI
	r.HandleFunc("/admin/panel", handleAdminPanel).Methods("GET")
	r.HandleFunc("/admin/panel/engines", handleAdminPanelEngines).Methods("GET")
	r.HandleFunc("/admin/settings-page", handleAdminSettingsPage).Methods("GET")
	r.HandleFunc("/admin/engine-test", handleEngineTest).Methods("GET")
	r.HandleFunc("/admin/engine-test-draft", handleEngineTestDraft).Methods("POST")
	r.HandleFunc("/admin/omlx-download-stream", handleOMLXDownloadStream).Methods("GET")
	r.HandleFunc("/admin/omlx-model-action", handleOMLXModelAction).Methods("POST")
	r.HandleFunc("/admin/engine-settings", handleEngineSettings).Methods("POST")
	r.HandleFunc("/admin/engine-remove", handleRemoveEngine).Methods("POST")
	r.HandleFunc("/admin/omlx-search", handleOMLXSearch).Methods("GET")
	r.HandleFunc("/admin/change-password", handleChangePassword).Methods("POST")
	r.HandleFunc("/admin/help", handleAdminHelp).Methods("GET")
	r.HandleFunc("/admin/logs", handleAdminLogs).Methods("GET")
	r.HandleFunc("/admin/logs/data", handleAdminLogsData).Methods("GET")
	r.HandleFunc("/admin/logs/system", handleAdminSystemLogs).Methods("GET")
	r.HandleFunc("/admin/logs/system/export", handleAdminSystemLogsExport).Methods("GET")
	r.HandleFunc("/admin/logs/system/reset", handleAdminSystemLogsReset).Methods("POST")
	r.HandleFunc("/admin/export-logs", handleExportAllLogs).Methods("GET")
	r.HandleFunc("/admin/reset-system", handleResetSystem).Methods("POST")
	r.HandleFunc("/admin/reset/{uid:[0-9]+}", handleAdminResetKey).Methods("POST")
	r.HandleFunc("/admin/update-rate-limit/{uid:[0-9]+}", handleUpdateRateLimit).Methods("POST")
	r.HandleFunc("/admin/set-quota/{uid:[0-9]+}", handleSetQuota).Methods("POST")

	r.HandleFunc("/register", handleRegister).Methods("POST")
	r.HandleFunc("/toggle/{uid:[0-9]+}", handleToggle).Methods("POST")
	r.HandleFunc("/export/{uid:[0-9]+}", handleExport).Methods("GET")
	r.HandleFunc("/confirm-delete/{uid:[0-9]+}", handleConfirmDelete).Methods("GET")
	r.HandleFunc("/delete/{uid:[0-9]+}", handleDelete).Methods("POST")
	r.HandleFunc("/users", handleUsers).Methods("GET")

	// The /v1 API: OpenAI-compatible routes and the Anthropic Messages API.
	apiSrv.Routes(r)

	// Prometheus metrics (admin session required).
	r.Handle("/metrics", metrics.Handler(cfg.MetricsToken, isAdminSession)).Methods("GET")

	return r
}

// middlewareChain is the middleware stack applied to every route, outermost
// first. It is a function rather than inline r.Use calls so that tests can drive
// requests through the real order instead of a hand-rebuilt copy of it —
// the ordering here is load-bearing and its failure mode is silent.
//
// Order matters throughout, and the first two are ordered the way they are for
// a reason that is easy to get backwards. Middleware defers unwind inside-out,
// so the layer that writes the panic response has to sit inside the layer that
// measures it. With recovery outermost — the intuitive arrangement — the panic
// unwound through metrics.Middleware before recovery ever saw it and took that
// layer's recording with it, so a recovered panic was missing from the request
// count and the latency histogram entirely. Deferring the recording on its own
// does not fix that, it only changes the symptom: metrics' defer would then run
// before recovery's and read a status nobody had written yet. Metrics outermost
// and recovery second is what makes the two agree.
//
// The cost is that a panic in metrics.Middleware itself is no longer caught here
// and falls through to net/http's per-connection recovery, which drops that one
// connection and logs it. That layer is a dozen lines of Prometheus calls with
// label counts fixed at compile time, so the exposure is small and the process
// still survives; keep it that way.
//
// Below those: cors, then auth (so logging can read the user from context),
// then rate limiting (which needs the same user from context to know whose
// bucket to draw from), then CSRF (which must reject before any handler
// mutates state), then logging.
func middlewareChain() []mux.MiddlewareFunc {
	return []mux.MiddlewareFunc{
		metrics.Middleware,
		httpx.Recovery(func(r *http.Request) { metrics.Panics.WithLabelValues(metrics.PathBucket(r.URL.Path)).Inc() }),
		api.CORS,
		apiSrv.Auth,
		apiSrv.RateLimit,
		csrfMiddleware,
		apiSrv.RequestLog,
	}
}

// ─────────────────────────────── Main ─────────────────────────────────────────

func main() {
	cfg = config.Load()

	// Logging
	syslogBuf = logging.NewBuffer()
	logLevel, levelOK := logging.ParseLevel(cfg.LogLevel)

	logOut, closeLog, logFileErr := logging.OpenOutput(cfg.LogFile)
	defer closeLog()

	slog.SetDefault(slog.New(logging.NewHandler(logOut, syslogBuf, logLevel)))

	// Reported only now, once there is a logger to report through.
	if !levelOK {
		slog.Warn("unrecognised LOG_LEVEL, using INFO", "value", cfg.LogLevel)
	}
	if logFileErr != nil {
		slog.Warn("could not open LOG_FILE, logging to stderr only",
			"path", cfg.LogFile, "err", logFileErr)
	}

	// Session store. The second key turns on AES encryption: with the hash
	// key alone the cookie is only signed, so its contents — CSRF token,
	// flash messages — are readable by anything that can see the cookie.
	//
	// With GW42_SESSION_KEY set, both keys are derived from it (one SHA-256
	// per key, domain-separated by suffix, so the two 32-byte keys never
	// share bytes) and sessions survive a restart. Unset, the keys are random
	// and a restart logs everyone out, as before.
	var hashKey, blockKey []byte
	if cfg.SessionKey != "" {
		h := sha256.Sum256([]byte(cfg.SessionKey + "|hash"))
		b := sha256.Sum256([]byte(cfg.SessionKey + "|block"))
		hashKey, blockKey = h[:], b[:]
	} else {
		hashKey = make([]byte, 32)
		blockKey = make([]byte, 32)
		rand.Read(hashKey)
		rand.Read(blockKey)
	}
	sessionStore = sessions.NewCookieStore(hashKey, blockKey)
	sessionStore.Options = &sessions.Options{
		MaxAge:   cfg.SessionTTL,
		HttpOnly: true,
		Secure:   cfg.TLSCert != "" && cfg.TLSKey != "",
		Path:     "/",
		// Lax, set explicitly: the zero value of http.SameSite omits the
		// attribute entirely, which leaves the behaviour up to each browser's
		// default. Lax stops the cookie riding along on cross-site POSTs,
		// which is the CSRF vector, while still surviving ordinary top-level
		// navigation to the admin panel.
		SameSite: http.SameSiteLaxMode,
	}

	// DB
	var err error
	st, err = store.Open(store.Options{
		DBPath:           cfg.DBPath,
		AdminPassword:    cfg.AdminPassword,
		MaxMsgLen:        cfg.MaxMsgLen,
		LogRetentionDays: cfg.LogRetentionDays,
	})
	if err != nil {
		slog.Error("Database initialization failed", "err", err)
		os.Exit(1)
	}
	// Engine cache (engines + their HTTP adapters). No engines configured yet
	// is not an error; one here means the list could not be read, so the
	// gateway starts with none rather than refusing to start.
	engineReg = engine.New(engine.Options{
		Settings:           st,
		Concurrency:        cfg.UpstreamConcurrency,
		UpstreamTimeoutSec: cfg.UpstreamTimeoutSec,
	})

	// The /v1 API. The store tells its rate limiter when a user's limit
	// changes or the system is reset, so in-memory buckets follow suit.
	apiSrv = api.New(api.Options{Config: cfg, Store: st, Engines: engineReg})
	st.OnUserLimitsChanged = apiSrv.DropUserLimiter
	st.OnReset = apiSrv.ResetLimiters
	if n, err := engineReg.MigrateLegacy(); err != nil {
		slog.Error("could not migrate legacy engines", "err", err)
	} else if n > 0 {
		slog.Warn("legacy engines migrated", "count", n)
	}
	if err := engineReg.Reload(); err != nil {
		slog.Error("could not load engines on startup", "err", err)
	}
	// Pre-build the routing index off the startup path: without this the
	// first routed request after a restart pays for every engine's probe
	// synchronously (currentRouteIndex's cold-start wait).
	go engineReg.RefreshRoutesAsync()

	// Templates
	initTemplates()

	// Background tasks
	startBackgroundTasks()

	// Log writers (batched, async). Cancelling the context drains the
	// in-flight buffers and exits cleanly.
	metrics.SetQueueDepthSource(st.QueueDepth)
	writersCtx, writersCancel := context.WithCancel(context.Background())
	waitWriters := st.StartLogWriters(writersCtx)

	// Router
	router := setupRouter()

	addr := "0.0.0.0:" + cfg.Port
	srv := &http.Server{
		Addr:              addr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20, // 1 MiB
		// No WriteTimeout: SSE streaming responses can legitimately exceed any fixed bound.
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	serverErr := make(chan error, 1)
	go func() {
		if cfg.TLSCert != "" && cfg.TLSKey != "" {
			slog.Info("Gateway42 listening (HTTPS)", "addr", addr, "cert", cfg.TLSCert)
			serverErr <- srv.ListenAndServeTLS(cfg.TLSCert, cfg.TLSKey)
		} else {
			slog.Info("Gateway42 listening (HTTP)", "addr", addr)
			serverErr <- srv.ListenAndServe()
		}
	}()

	select {
	case err := <-serverErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server error", "err", err)
			os.Exit(1)
		}
	case <-ctx.Done():
		slog.Info("Shutdown signal received, draining connections...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			slog.Error("graceful shutdown failed", "err", err)
		}
		// Stop log writers and wait for them to drain in-flight batches.
		writersCancel()
		waitWriters()
		// Not deferred: this runs only on the clean-shutdown path, after the
		// writers have drained, and the error is the last chance to learn
		// that the WAL did not checkpoint cleanly — which is exactly the
		// state the zero-byte-WAL recovery in store.Open exists to clean up after.
		if err := st.Close(); err != nil {
			slog.Error("closing database", "err", err)
		}
		slog.Info("Shutdown complete")
	}
}

// clientIP resolves the caller's address for logging with the configured
// trusted proxies. Transitional: removed once its callers move into packages.
func clientIP(r *http.Request) string { return httpx.ClientIP(r, cfg.TrustedProxies) }
