package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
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

// Config holds the application configuration
type Config struct {
	DBPath        string
	AdminPassword string
	DefaultRL     int
	SessionTTL    int
	MaxMsgLen     int
	// MaxInputLen caps the text of each message sent to an engine, in bytes;
	// 0 (the default) means no per-message cap. Separate from MaxMsgLen,
	// which bounds what the audit log stores. See truncateEngineInput.
	MaxInputLen int
	// FetchImageURLs lets the gateway download http(s) images for engines
	// that only take inline images (oMLX). See remote_images.go.
	FetchImageURLs bool
	// UpstreamTimeoutSec bounds a single non-streaming engine call, in
	// seconds. See upstreamChatTimeout.
	UpstreamTimeoutSec int
	// MCPMode is GW42_MCP: "off" disables backend MCP support (the relayed
	// /v1/mcp endpoints and the execution of backend MCP tool calls).
	MCPMode string
	// MCPMaxRounds bounds how many rounds of backend MCP tool calls one
	// request may execute (GW42_MCP_MAX_ROUNDS, default 8).
	MCPMaxRounds int
	// MaxRequestBytes bounds an API request body. It is its own setting, not
	// a multiple of MaxMsgLen: a Claude Desktop / Cowork / Claude Code request
	// carries the whole conversation — tool definitions, every earlier turn
	// and base64 screenshots — so a long session outgrows any per-message
	// figure, and the old 8 × MaxMsgLen (2 MiB) answered 413 well inside the
	// model's context window. The default matches the Anthropic API's own
	// 32 MB request limit, the size these clients are built to stay under.
	MaxRequestBytes     int
	LogLevel            string
	LogFile             string
	Port                string
	TLSCert             string
	TLSKey              string
	UpstreamConcurrency int

	// LogRetentionDays bounds how long rows stay in the logs and request_logs
	// tables. Interaction logs hold full prompts and responses (up to
	// MaxMsgLen each), so an unbounded table grows with traffic and holds
	// user content indefinitely. 0 disables pruning.
	LogRetentionDays int

	// MetricsToken, when set, lets a scraper read /metrics with
	// "Authorization: Bearer <token>". Without it /metrics needs an admin
	// session cookie, which Prometheus cannot present.
	MetricsToken string

	// SessionKey, when set, derives the cookie store's hash and block keys
	// from it, so admin sessions survive a restart. Unset keeps the previous
	// behaviour: random keys, every session invalidated on restart — which
	// is the safer default, since a forgotten key is also an unrotated one.
	SessionKey string

	// TrustedProxies, when non-empty, bounds which hops may assert a caller's
	// identity through X-Forwarded-For: clientIP then walks the chain from
	// the closest hop outward and returns the first entry not in this set.
	// Empty keeps the legacy behaviour (first XFF entry wins). Log accuracy
	// only — clientIP is never an authorization input.
	TrustedProxies []string
}

var cfg Config

// getEnv retrieves an environment variable or returns a fallback value
func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// getEnvInt retrieves an integer environment variable or returns a fallback value
func getEnvInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if i, err := strconv.Atoi(v); err == nil {
			return i
		}
	}
	return fallback
}

// loadConfig loads the application configuration from environment variables
func loadConfig() Config {
	// TRUSTED_PROXIES is a comma-separated list of CIDRs or IPs. Split and
	// trim here, once, at load: the point of use (clientIP) is on the
	// request path, and a raw env value is exactly what should be normalised
	// before it is consulted.
	var trustedProxies []string
	if raw := getEnv("TRUSTED_PROXIES", ""); raw != "" {
		for _, p := range strings.Split(raw, ",") {
			if p = strings.TrimSpace(p); p != "" {
				trustedProxies = append(trustedProxies, p)
			}
		}
	}
	c := Config{
		DBPath:              getEnv("GW42_DB_PATH", "./db/gateway.db"),
		AdminPassword:       getEnv("ADMIN_PASSWORD", ""),
		DefaultRL:           getEnvInt("DEFAULT_RATE_LIMIT", 10),
		SessionTTL:          getEnvInt("SESSION_TIMEOUT", 3600),
		MaxMsgLen:           getEnvInt("MAX_MESSAGE_LENGTH", 262144), // ~256KB
		MaxInputLen:         getEnvInt("GW42_MAX_INPUT_LENGTH", 0),
		FetchImageURLs:      getEnv("GW42_FETCH_IMAGE_URLS", "true") != "false",
		UpstreamTimeoutSec:  getEnvInt("GW42_UPSTREAM_TIMEOUT", 600),
		MCPMode:             strings.ToLower(getEnv("GW42_MCP", "on")),
		MCPMaxRounds:        getEnvInt("GW42_MCP_MAX_ROUNDS", 8),
		MaxRequestBytes:     getEnvInt("GW42_MAX_REQUEST_BYTES", defaultMaxRequestBytes),
		LogLevel:            getEnv("LOG_LEVEL", "INFO"),
		LogFile:             getEnv("LOG_FILE", "./logs/gateway.log"),
		Port:                getEnv("PORT", "7000"),
		TLSCert:             getEnv("TLS_CERT", ""),
		TLSKey:              getEnv("TLS_KEY", ""),
		UpstreamConcurrency: getEnvInt("GW42_UPSTREAM_CONCURRENCY", 8),
		LogRetentionDays:    getEnvInt("GW42_LOG_RETENTION_DAYS", 30),
		MetricsToken:        getEnv("GW42_METRICS_TOKEN", ""),
		SessionKey:          getEnv("GW42_SESSION_KEY", ""),
		TrustedProxies:      trustedProxies,
	}
	return c
}

// ─────────────────────────────── Types ─────────────────────────────────────────

// User represents a user in the system
type User struct {
	ID        int
	Name      string
	APIKey    string
	Status    string
	RateLimit int
	CreatedAt string
	// KeyExpiresAt is the rotation grace-period deadline for the current key
	// (RFC3339 UTC, "" = no expiry). auth.go/db.go check it on every lookup
	// via keyIsExpired, so it has to reach the handlers in the struct, not
	// just be scanned into a throwaway row.
	KeyExpiresAt string
}

// LogRow represents a log entry for system logs
type LogRow struct {
	ID       int
	Name     string
	Model    string
	Prompt   string
	Response string
	TS       string
}

// UserLogRow represents a log entry for user-specific logs
type UserLogRow struct {
	ID       int
	Model    string
	Prompt   string
	Response string
	TS       string
}

// ModelDetail holds information about a model
type ModelDetail struct {
	Name string
	Size string
	// oMLX models: Manageable when the engine is oMLX (load, unload, delete
	// apply), Loaded / Loading from its /v1/models/status. Downloads is a
	// Hugging Face search result's download count.
	Manageable bool
	Loaded     bool
	Loading    bool
	Downloads  int
}

// FlashMsg represents a flash message for UI notifications
type FlashMsg struct {
	Category string `json:"c"`
	Message  string `json:"m"`
}

// SysLogEntry represents an entry in the system log
type SysLogEntry struct {
	TS    string `json:"ts"`
	Level string `json:"level"`
	Name  string `json:"name"`
	Msg   string `json:"msg"`
}

// RequestLogRow represents a row in the HTTP request log
type RequestLogRow struct {
	ID             int    `json:"ID"`
	TS             string `json:"TS"`
	Method         string `json:"Method"`
	Path           string `json:"Path"`
	ClientIP       string `json:"ClientIP"`
	UserName       string `json:"Name"`
	StatusCode     int    `json:"Status"`
	RequestID      string `json:"RequestID"`
	ModelRequested string `json:"ModelRequested"`
	ModelServed    string `json:"ModelServed"`
	EngineName     string `json:"EngineName"`
	EngineType     string `json:"EngineType"`
	Streamed       int    `json:"Streamed"`
	TTFTMs         int    `json:"TTFTMs"`
	DurationMs     int    `json:"DurationMs"`
	InTokens       int    `json:"InTokens"`
	OutTokens      int    `json:"OutTokens"`
	StopReason     string `json:"StopReason"`
	Outcome        string `json:"Outcome"`
	UpstreamError  string `json:"UpstreamError"`
	UserAgent      string `json:"UserAgent"`
}

// ─── Template data structs ────────────────────────────────────────────────────

// BaseData holds common data for all templates
type BaseData struct {
	Flashes     []FlashMsg
	CurrentPath string
	CSRFToken   string
	NavEngines  []NavEngine // sidebar engine box; nil when not an admin session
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
	Users        []User
	Engines      []EngineConfig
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
	Engines            []EngineConfig
	EngineURLs         map[string]string
	EngineStatus       map[string]bool
	EngineModelDetails map[string][]ModelDetail // engineID → model details
	SearchResults      []ModelDetail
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

// Global variables
//
// db     — writer pool, single connection. All Exec/INSERT/UPDATE/DELETE and
//
//	tx.Begin() that mutates state must go through this handle.
//
// dbRead — reader pool, multi-connection, opened with mode=ro. All Query/
//
//	QueryRow that does not need write semantics goes here. Attempting
//	to write via dbRead returns SQLITE_READONLY.
var (
	db           *sql.DB
	dbRead       *sql.DB
	sessionStore *sessions.CookieStore
	syslogBuf    *SyslogBuffer
	tmpls        map[string]*template.Template
)

// ─────────────────────────────── Syslog buffer ────────────────────────────────

const maxSyslogEntries = 500

type SyslogBuffer struct {
	mu  sync.RWMutex
	buf []SysLogEntry
}

func newSyslogBuffer() *SyslogBuffer {
	return &SyslogBuffer{buf: make([]SysLogEntry, 0, maxSyslogEntries)}
}

func (s *SyslogBuffer) Add(e SysLogEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.buf) >= maxSyslogEntries {
		s.buf = s.buf[1:]
	}
	s.buf = append(s.buf, e)
}

func (s *SyslogBuffer) Entries() []SysLogEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := make([]SysLogEntry, len(s.buf))
	copy(cp, s.buf)
	return cp
}

func (s *SyslogBuffer) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf = s.buf[:0]
}

// bufSlogHandler is a slog.Handler that feeds records into SyslogBuffer.
type bufSlogHandler struct {
	buf   *SyslogBuffer
	level slog.Level
}

func (h *bufSlogHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.level
}

func (h *bufSlogHandler) Handle(_ context.Context, r slog.Record) error {
	h.buf.Add(SysLogEntry{
		TS:    r.Time.UTC().Format("2006-01-02T15:04:05"),
		Level: r.Level.String(),
		Name:  "gateway42",
		Msg:   r.Message,
	})
	return nil
}

func (h *bufSlogHandler) WithAttrs(_ []slog.Attr) slog.Handler { return h }
func (h *bufSlogHandler) WithGroup(_ string) slog.Handler      { return h }

// multiSlogHandler fans out to two slog.Handlers.
type multiSlogHandler struct{ a, b slog.Handler }

func (m *multiSlogHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return m.a.Enabled(ctx, level) || m.b.Enabled(ctx, level)
}
func (m *multiSlogHandler) Handle(ctx context.Context, r slog.Record) error {
	if m.a.Enabled(ctx, r.Level) {
		_ = m.a.Handle(ctx, r)
	}
	if m.b.Enabled(ctx, r.Level) {
		_ = m.b.Handle(ctx, r)
	}
	return nil
}
func (m *multiSlogHandler) WithAttrs(a []slog.Attr) slog.Handler {
	return &multiSlogHandler{m.a.WithAttrs(a), m.b.WithAttrs(a)}
}
func (m *multiSlogHandler) WithGroup(name string) slog.Handler {
	return &multiSlogHandler{m.a.WithGroup(name), m.b.WithGroup(name)}
}

// slogRequestIDKey is the context key requestLoggingMiddleware stores the
// request id under, so every log line emitted with that context — engine
// calls, stream failures, quota warnings — carries the same id the client
// sees in X-Request-ID and the request_logs row stores.
type slogRequestIDKey struct{}

// requestIDHandler appends request_id to every record whose context carries
// one, then delegates to the wrapped handler.
//
// A context-driven wrapper rather than threading the id into each slog call:
// the log sites in the request path are open (any handler or helper can log
// mid-request), so naming them one by one would miss the next one added,
// while the handler sees the context either way. The record is only touched
// when the context actually carries an id, so log lines outside the request
// path — startup, background tasks — are byte-identical to before.
type requestIDHandler struct {
	inner slog.Handler
}

func (h *requestIDHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.inner.Enabled(ctx, level)
}

func (h *requestIDHandler) Handle(ctx context.Context, r slog.Record) error {
	if id, ok := ctx.Value(slogRequestIDKey{}).(string); ok && id != "" {
		r.AddAttrs(slog.String("request_id", id))
	}
	return h.inner.Handle(ctx, r)
}

func (h *requestIDHandler) WithAttrs(a []slog.Attr) slog.Handler {
	return &requestIDHandler{inner: h.inner.WithAttrs(a)}
}

func (h *requestIDHandler) WithGroup(name string) slog.Handler {
	return &requestIDHandler{inner: h.inner.WithGroup(name)}
}

// parseLogLevel maps LOG_LEVEL onto a slog level. WARNING is accepted
// alongside WARN because the documented values follow Python's logging names.
// ok is false for anything unrecognised, which falls back to INFO.
func parseLogLevel(s string) (level slog.Level, ok bool) {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "DEBUG":
		return slog.LevelDebug, true
	case "INFO", "":
		return slog.LevelInfo, true
	case "WARN", "WARNING":
		return slog.LevelWarn, true
	case "ERROR":
		return slog.LevelError, true
	}
	return slog.LevelInfo, false
}

// openLogOutput returns the writer the text log goes to: stderr, plus the file
// at path when one is configured.
//
// The file is skipped when stderr already *is* that file. install.sh points
// both launchd's StandardErrorPath and LOG_FILE at the same log, and writing
// to it twice would double every line. The returned close func is always safe
// to call. A file that cannot be opened is reported, not fatal: losing the
// file copy is better than refusing to start.
func openLogOutput(path string) (out io.Writer, closeFn func(), err error) {
	noop := func() {}
	if path == "" {
		return os.Stderr, noop, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return os.Stderr, noop, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return os.Stderr, noop, err
	}
	closeFn = func() { _ = f.Close() }

	fileInfo, fErr := f.Stat()
	errInfo, sErr := os.Stderr.Stat()
	if fErr == nil && sErr == nil && os.SameFile(fileInfo, errInfo) {
		return os.Stderr, closeFn, nil
	}
	return io.MultiWriter(os.Stderr, f), closeFn, nil
}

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
		bd.NavEngines = navEngines()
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
func getEngineURLs(engines []EngineConfig) map[string]string {
	urls := make(map[string]string)
	for _, e := range engines {
		urls[fmt.Sprintf("%d", e.ID)] = engineEndpoint(e)
	}
	return urls
}

// engineEndpoint returns the full endpoint for an engine config.
func engineEndpoint(cfg EngineConfig) string {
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
	truncateLegacyRateLimitTable()

	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			sweepIdleLimiters()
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
		runSQLiteMaintenance()
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			runSQLiteMaintenance()
		}
	}()
}

// runLogPrune executes one retention sweep and logs the outcome. Failure is
// not fatal: the next tick retries, and serving traffic matters more than
// reclaiming disk.
func runLogPrune() {
	logs, requests, err := pruneLogs()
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

var corsHeaders = map[string]string{
	"Access-Control-Allow-Origin":  "*",
	"Access-Control-Allow-Methods": "GET, POST, OPTIONS",
	"Access-Control-Allow-Headers": "Authorization, Content-Type, X-Api-Key, Anthropic-Version, Anthropic-Beta",
	"Access-Control-Max-Age":       "86400",
}

// ─────────────────────────────── Request logging ──────────────────────────────

// statusRecorder wraps an http.ResponseWriter to capture the status code for
// metrics and request logging, and to record whether the response has been
// committed. The commit flag is what lets recoveryMiddleware tell a panic it
// can still answer with a status code from one it can only append to.
type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func newStatusRecorder(w http.ResponseWriter) *statusRecorder {
	return &statusRecorder{ResponseWriter: w, status: 200}
}

func (r *statusRecorder) WriteHeader(code int) {
	// First call wins, matching net/http: a second WriteHeader is ignored there
	// with a warning, so recording the later code would misreport the response.
	if !r.wrote {
		r.status = code
		r.wrote = true
	}
	r.ResponseWriter.WriteHeader(code)
}

// Write marks the response committed. net/http sends an implicit 200 on the
// first write, so a handler that never calls WriteHeader — a rendered template,
// say — still leaves a panic handler nothing it can amend.
func (r *statusRecorder) Write(b []byte) (int, error) {
	r.wrote = true
	return r.ResponseWriter.Write(b)
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Hijack forwards the raw-connection handoff. The embedded field is the
// http.ResponseWriter *interface*, so the concrete writer's own Hijack is not
// promoted through it — without this method the wrapper silently fails every
// http.Hijacker assertion, and the first handler that wanted to upgrade a
// connection or take over the socket would get its error far from the cause.
//
// A successful hijack is recorded as committed. The status is then whatever was
// already flushed, or nothing at all if the handler wrote its protocol bytes
// directly, and marking it written is what keeps writePanicResponse from
// appending an "Internal server error" body to a connection that now carries
// raw protocol. A failed hijack leaves the response amendable as before.
func (r *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("response writer does not implement http.Hijacker")
	}
	conn, rw, err := h.Hijack()
	if err == nil {
		r.wrote = true
	}
	return conn, rw, err
}

// ReadFrom preserves io.Copy's copy-to-completion fast path — sendfile for the
// embedded static files — which the same interface-embedding gap would
// otherwise cost. The fallback is only about not losing the fast path
// gratuitously; the response is committed by the first byte either way, which
// is why the flag is set for both branches.
func (r *statusRecorder) ReadFrom(src io.Reader) (n int64, err error) {
	defer func() { r.wrote = true }()
	if rf, ok := r.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}
	return io.Copy(r.ResponseWriter, src)
}

// ensureRecorder returns the statusRecorder already in play, or installs one.
//
// Three middlewares need the status: metrics, recovery and the request log.
// Wrapping once each stacked three recorders per request, and only the
// innermost saw the handler's own WriteHeader — the outer two recorded whatever
// their child had passed through, which happened to agree only because the
// wrapper is transparent. Sharing one makes the agreement structural instead of
// accidental, and it is what lets metrics read the status recovery wrote.
//
// A writer that is not a recorder is wrapped, so calling any of these
// middlewares standalone (as the tests do) still works.
func ensureRecorder(w http.ResponseWriter) *statusRecorder {
	if rec, ok := w.(*statusRecorder); ok {
		return rec
	}
	return newStatusRecorder(w)
}

// panicStatus reports the status the client will actually observe for a
// response that is unwinding a panic. writePanicResponse can only supply a
// status while nothing has been written; once the response is committed the
// status on the wire is already fixed and a panic can at most append to the
// body. Both the response and the request log read this, so the two cannot
// disagree about what the caller saw.
func panicStatus(rec *statusRecorder) int {
	if rec.wrote {
		return rec.status
	}
	return http.StatusInternalServerError
}

// userCtxKey is the context key under which the authenticated User is stored
// by apiAuthMiddleware. Handlers retrieve via userFromContext.
type userCtxKey struct{}

func userFromContext(r *http.Request) *User {
	u, _ := r.Context().Value(userCtxKey{}).(*User)
	return u
}

// apiAuthMiddleware resolves the Bearer-token user once for /v1/* routes and
// stores it in the request context. Downstream handlers and the request
// logger read it back from context instead of re-resolving — halving DB/cache
// lookups on the hot path.
func apiAuthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/") || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		// Errors on the Anthropic routes use Anthropic's envelope: Claude Code
		// parses error.type to decide whether to re-prompt for credentials.
		writeErr := apiErrorWriter(writeOpenAIError)
		if strings.HasPrefix(r.URL.Path, "/v1/messages") {
			writeErr = writeAnthropicError
		}
		key := apiKeyFromRequest(r)
		if key == "" {
			writeErr(w, http.StatusUnauthorized, "Missing API key", "authentication_error")
			return
		}
		u, err := getUserByAPIKey(key)
		if err != nil || u == nil || u.Status != "active" {
			writeErr(w, http.StatusUnauthorized, "Invalid API key", "authentication_error")
			return
		}
		ctx := context.WithValue(r.Context(), userCtxKey{}, u)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// rateLimitMiddleware enforces the caller's per-minute limit for every /v1/*
// route, so a client over its limit is turned away before it reaches a
// handler — including /v1/models, which previously had no inline check and
// was the one /v1 endpoint a client could hammer for free.
//
// It sits after apiAuthMiddleware in the chain and reads the user from the
// context that middleware installed: there is nothing to rate-limit when the
// user is absent, because auth has already answered (a /v1/ request without
// a valid key never passes apiAuthMiddleware). The error envelope follows
// the path exactly as apiAuthMiddleware picks its writer: Anthropic clients
// read error.type to decide how to react.
//
// No Retry-After header: the token bucket refills gradually across the
// minute rather than resetting at a known instant, so any single value
// would be a guess. A client that backs off briefly will find room; telling
// it a specific time it cannot be true would be worse.
func rateLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/") || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		user := userFromContext(r)
		if user == nil {
			// Auth already rejected this request (or the path is not one it
			// guards); there is no identity to limit.
			next.ServeHTTP(w, r)
			return
		}
		writeErr := apiErrorWriter(writeOpenAIError)
		if strings.HasPrefix(r.URL.Path, "/v1/messages") {
			writeErr = writeAnthropicError
		}
		if !defaultLimiter.Allow(user.ID, user.RateLimit) {
			// Same counter the inline checks fed before the middleware took
			// over, so /metrics does not show a gap in the move.
			metricRateLimited.Inc()
			writeErr(w, http.StatusTooManyRequests, "Rate limit exceeded", "rate_limit_error")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// apiKeyFromRequest extracts the caller's Gateway42 API key, or "" if none.
//
// OpenAI SDKs send "Authorization: Bearer <key>". Anthropic SDKs — and so
// Claude Code — send "x-api-key: <key>" when configured with
// ANTHROPIC_API_KEY, and Bearer only with ANTHROPIC_AUTH_TOKEN.
//
// x-api-key is accepted on the Anthropic routes only: each protocol's clients
// keep to their own wire format, so an OpenAI-path request that forgot
// Authorization still fails loudly instead of authenticating through a header
// some proxies strip or log differently. Bearer is checked first on every
// path, so when a client sends both, the Bearer identity wins.
func apiKeyFromRequest(r *http.Request) string {
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		return auth[7:]
	}
	if strings.HasPrefix(r.URL.Path, "/v1/messages") {
		return r.Header.Get("x-api-key")
	}
	return ""
}

func requestLoggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/") {
			next.ServeHTTP(w, r)
			return
		}

		detail, r := newRequestDetail(r)
		// The client sees the same id the audit row stores, so an error it
		// displays traces to exactly one row: search the id on the Logs page.
		w.Header().Set("X-Request-ID", detail.id)
		// Same id into the log context: app-log lines emitted with this
		// request's context pick it up via requestIDHandler, so a line and
		// the audit row it belongs to share one join key.
		r = r.WithContext(context.WithValue(r.Context(), slogRequestIDKey{}, detail.id))

		rec := ensureRecorder(w)

		// Deferred, so a panic below still produces an audit row. This layer sits
		// inside recoveryMiddleware, so at this point the 500 has not been written
		// yet — panicStatus supplies the status recovery is about to present,
		// rather than the 200 the recorder still holds.
		panicking := true
		defer func() {
			detail.duration = time.Since(detail.start)
			status := rec.status
			if panicking {
				status = panicStatus(rec)
			}

			var userName string
			if u := userFromContext(r); u != nil {
				userName = u.Name
			}

			// Non-blocking: enqueueRequestLog drops on overflow rather than
			// spawning unbounded goroutines.
			insertRequestLog(r.Method, r.URL.Path, clientIP(r), userName, status, detail)
		}()

		next.ServeHTTP(rec, r)
		panicking = false
	})
}

// clientIP extracts the caller's address for logging. It is log metadata
// only, never an authorization input.
//
// With no trusted proxies configured the first X-Forwarded-For entry wins,
// which is the client's own claim and spoofable when Gateway42 is exposed
// directly. With a trusted set (TRUSTED_PROXIES) the chain is walked from
// the closest hop toward the client — the rightmost entry is what the
// connection's peer recorded, so it is the first to be believed — and the
// first entry not covered by the set is the real client. Entries appended by
// a trusted proxy are believed; entries from anything outside the set are
// not, and a middle hop cannot launder a spoofed left-side entry by
// appending itself on the right.
func clientIP(r *http.Request) string {
	if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
		entries := strings.Split(forwarded, ",")
		if len(cfg.TrustedProxies) == 0 {
			// Legacy behaviour: trust the first entry as-is.
			return strings.TrimSpace(entries[0])
		}
		// Right to left as the chain was built. An entry that does not parse
		// cannot be shown to be a trusted proxy, so it stands as the client
		// (garbage in the header shows up as garbage in the log, which is
		// how a tampering attempt becomes visible).
		for i := len(entries) - 1; i >= 0; i-- {
			entry := strings.TrimSpace(entries[i])
			if entry == "" {
				continue
			}
			if ip := net.ParseIP(entry); ip == nil || !ipInTrustedProxies(ip, cfg.TrustedProxies) {
				return entry
			}
		}
		// Every entry is a trusted proxy, so the chain adds nothing beyond
		// what the socket knows.
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// ipInTrustedProxies reports whether ip is covered by the trusted set: an
// entry matches when it is the same IP or a CIDR whose network contains ip.
// Entries that are neither a parseable IP nor a CIDR match nothing — a typo
// in TRUSTED_PROXIES must not widen the trusted set.
func ipInTrustedProxies(ip net.IP, proxies []string) bool {
	for _, p := range proxies {
		if e := net.ParseIP(p); e != nil {
			if ip.Equal(e) {
				return true
			}
			continue
		}
		if _, network, err := net.ParseCIDR(p); err == nil && network.Contains(ip) {
			return true
		}
	}
	return false
}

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
	r.PathPrefix("/v1/").Methods("OPTIONS").HandlerFunc(handleCorsPreflight)

	r.Use(middlewareChain()...)

	// Public
	r.HandleFunc("/", handleIndex).Methods("GET")
	r.HandleFunc("/health", handleHealth).Methods("GET")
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

	// OpenAI-compatible API
	r.HandleFunc("/v1/models", handleListModels).Methods("GET")
	r.HandleFunc("/v1/whoami", handleWhoami).Methods("GET")
	r.HandleFunc("/v1/chat/completions", handleChatCompletions).Methods("POST")
	r.HandleFunc("/v1/embeddings", handleEmbeddings).Methods("POST")
	r.HandleFunc("/v1/mcp/tools", handleMCPTools).Methods("GET")
	r.HandleFunc("/v1/mcp/servers", handleMCPServers).Methods("GET")
	r.HandleFunc("/v1/mcp/execute", handleMCPExecute).Methods("POST")
	for _, p := range passthroughPaths {
		r.HandleFunc(p, handlePassthrough).Methods("POST")
	}

	// Anthropic Messages API (Claude Code, Anthropic SDKs)
	r.HandleFunc("/v1/messages", handleMessages).Methods("POST")
	r.HandleFunc("/v1/messages/count_tokens", handleCountTokens).Methods("POST")

	// Prometheus metrics (admin session required).
	r.Handle("/metrics", handleMetrics()).Methods("GET")

	return r
}

func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			for k, v := range corsHeaders {
				w.Header().Set(k, v)
			}
		}
		next.ServeHTTP(w, r)
	})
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
// unwound through metricsMiddleware before recovery ever saw it and took that
// layer's recording with it, so a recovered panic was missing from the request
// count and the latency histogram entirely. Deferring the recording on its own
// does not fix that, it only changes the symptom: metrics' defer would then run
// before recovery's and read a status nobody had written yet. Metrics outermost
// and recovery second is what makes the two agree.
//
// The cost is that a panic in metricsMiddleware itself is no longer caught here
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
		metricsMiddleware,
		recoveryMiddleware,
		corsMiddleware,
		apiAuthMiddleware,
		rateLimitMiddleware,
		csrfMiddleware,
		requestLoggingMiddleware,
	}
}

// recoveryMiddleware turns a panic in any handler below it into a response
// instead of an abruptly closed connection. It runs inside metricsMiddleware so
// that the status it writes is on the recorder before the metrics are read; see
// the ordering comment on the middleware chain in setupRoutes.
func recoveryMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := ensureRecorder(w)
		defer func() {
			if err := recover(); err != nil {
				// Counted separately because the status metric cannot carry this:
				// a panic mid-stream is honestly recorded as the 200 the client
				// received, so without its own counter it is invisible to metrics.
				metricPanics.WithLabelValues(pathBucket(r.URL.Path)).Inc()

				slog.Error("panic recovered", "err", err, "path", r.URL.Path,
					"stack", string(debug.Stack()))
				writePanicResponse(rec, r)
			}
		}()
		next.ServeHTTP(rec, r)
	})
}

// writePanicResponse reports a recovered panic in a form the client can
// actually parse. The response's own state picks the shape, because a panic can
// land at three different points:
//
//   - Nothing written yet. A real status code is still available, so a /v1/
//     caller gets the same OpenAI error envelope it parses every other error
//     with, and the admin UI gets plain text as before.
//   - Mid-stream. The 200 and the text/event-stream headers are already out and
//     the status cannot change, so an error frame followed by [DONE] is the only
//     way to tell an accumulating client that its completion is truncated. This
//     is deliberately the same shape streamCompletion emits for an upstream read
//     failure, so a client needs one code path for both.
//   - Committed as something else — a half-rendered admin page, say. Anything
//     written now would append garbage to it, so the log entry above is the only
//     report. Attempting a status here is what produced net/http's "superfluous
//     WriteHeader call" noise before.
func writePanicResponse(rec *statusRecorder, r *http.Request) {
	switch {
	case !rec.wrote:
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			jsonResponse(rec, http.StatusInternalServerError,
				openaiError("Internal server error", "api_error"))
			return
		}
		http.Error(rec, "Internal server error", http.StatusInternalServerError)

	case strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream"):
		if b, err := json.Marshal(openaiError("Internal server error", "api_error")); err == nil {
			fmt.Fprintf(rec, "data: %s\n\n", b)
		}
		fmt.Fprint(rec, "data: [DONE]\n\n")
		rec.Flush()
	}
}

// ─────────────────────────────── Main ─────────────────────────────────────────

func main() {
	cfg = loadConfig()

	// Logging
	syslogBuf = newSyslogBuffer()
	logLevel, levelOK := parseLogLevel(cfg.LogLevel)

	logOut, closeLog, logFileErr := openLogOutput(cfg.LogFile)
	defer closeLog()

	textH := slog.NewTextHandler(logOut, &slog.HandlerOptions{Level: logLevel})
	bufH := &bufSlogHandler{buf: syslogBuf, level: logLevel}
	// The request-id wrapper is outermost so every log line — text and
	// buffer alike — joins to its audit row by the same key.
	slog.SetDefault(slog.New(&requestIDHandler{inner: &multiSlogHandler{a: textH, b: bufH}}))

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
	if err := initDB(); err != nil {
		slog.Error("Database initialization failed", "err", err)
		os.Exit(1)
	}

	// Engine cache (engines + their HTTP adapters). No engines configured yet
	// is not an error; one here means the list could not be read, so the
	// gateway starts with none rather than refusing to start.
	if n, err := migrateLegacyEngines(); err != nil {
		slog.Error("could not migrate legacy engines", "err", err)
	} else if n > 0 {
		slog.Warn("legacy engines migrated", "count", n)
	}
	if err := reloadEngineCache(); err != nil {
		slog.Error("could not load engines on startup", "err", err)
	}
	// Pre-build the routing index off the startup path: without this the
	// first routed request after a restart pays for every engine's probe
	// synchronously (currentRouteIndex's cold-start wait).
	go refreshRouteIndexAsync()

	// Templates
	initTemplates()

	// Background tasks
	startBackgroundTasks()

	// Log writers (batched, async). Cancelling the context drains the
	// in-flight buffers and exits cleanly.
	writersCtx, writersCancel := context.WithCancel(context.Background())
	waitWriters := startLogWriters(writersCtx)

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
		// Not deferred: these run only on the clean-shutdown path, after the
		// writers have drained, and the errors are the last chance to learn
		// that the WAL did not checkpoint cleanly — which is exactly the
		// state the zero-byte-WAL recovery in initDB exists to clean up after.
		if dbRead != nil {
			if err := dbRead.Close(); err != nil {
				slog.Error("closing reader pool", "err", err)
			}
		}
		if db != nil {
			if err := db.Close(); err != nil {
				slog.Error("closing writer pool", "err", err)
			}
		}
		slog.Info("Shutdown complete")
	}
}
