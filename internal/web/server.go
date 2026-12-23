// Package web is Gateway42's admin console: the login, dashboard, settings,
// logs and help pages, client (user) management, engine and oMLX model
// management, and the cookie sessions, flash messages and CSRF protection
// they rely on.
//
// A Server holds everything those handlers need. main creates one, installs
// its CSRF middleware in the shared chain and registers its routes.
package web

import (
	"crypto/rand"
	"crypto/sha256"
	"html/template"
	"io/fs"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"gateway42/internal/boxtls"
	"gateway42/internal/config"
	"gateway42/internal/engine"
	"gateway42/internal/host"
	"gateway42/internal/httpx"
	"gateway42/internal/logging"
	"gateway42/internal/monitor"
	"gateway42/internal/omlx"
	"gateway42/internal/store"

	"github.com/gorilla/mux"
	"github.com/gorilla/sessions"
)

// Options are a Server's dependencies.
type Options struct {
	Config  config.Config
	Store   *store.Store
	Engines *engine.Registry
	// Logs is the in-memory application log the System Logs page shows.
	Logs *logging.Buffer

	// The embedded asset trees: Templates holds templates/, Static holds
	// static/, Images holds images/.
	Templates fs.FS
	Static    fs.FS
	Images    fs.FS
	// DevDir, when set (GW42_DEV_DIR), names a checkout whose templates/ and
	// static/ are served instead of the embedded copies, re-read on every
	// request, so an edit shows on the next reload with no rebuild.
	// Development only.
	DevDir string

	// OMLX is the oMLX overview cache, shared with the monitor; nil makes a
	// 2 s one of its own. Monitor is the background monitor; nil (tests) means
	// pages that read it say "Reading the box…".
	OMLX    *omlx.Cache
	Monitor *monitor.Monitor

	// Home is the folder "~" means in a service's log path; "" = the user's.
	Home string

	// TLS is the HTTPS certificate manager; nil when GW42_TLS=off.
	TLS *boxtls.Manager
}

// Server is the admin console.
type Server struct {
	cfg      config.Config
	store    *store.Store
	engines  *engine.Registry
	logs     *logging.Buffer
	sessions *sessions.CookieStore
	login    *loginGuard

	// tls is the certificate manager (nil with GW42_TLS=off); lanHTTP is
	// the admin's "plain HTTP on the network" switch, read on every request.
	tls     *boxtls.Manager
	lanHTTP atomic.Bool

	templateFS fs.FS
	staticFS   fs.FS
	imageFS    fs.FS
	devDir     string
	tmpls      map[string]*template.Template

	// omlx caches each oMLX engine's live overview for the Engines page and
	// the dashboard tile (2s, so many open pages cost oMLX one round).
	omlx *omlx.Cache
	// monitor is the background monitor (nil in most tests).
	monitor *monitor.Monitor
	// loads runs oMLX model loads in the background for the Models tab.
	loads *loadTracker

	// The Service tab: the host's tools (swapped in tests), how long an
	// action waits for oMLX to come up or go down and how often it looks,
	// the server log to show ("" = oMLX's own), and per-engine state.
	runner      host.Runner
	svcWait     time.Duration
	svcTick     time.Duration
	omlxLogPath string
	longWait    time.Duration // replaces a kind's StartWait when set (tests)
	switchWait  time.Duration // how long an image model switch may take to answer
	svc         *serviceState
	updMu       sync.Mutex // guards changes to the stored engineUpdate states
	home        string     // what "~" means in a service's log path
}

// New returns a Server for opts, with its session store keyed and its page
// templates parsed. A template that does not parse panics: the binary embeds
// them, so that is a build defect, not a runtime condition.
func New(opts Options) *Server {
	ws := &Server{
		cfg:        opts.Config,
		store:      opts.Store,
		engines:    opts.Engines,
		logs:       opts.Logs,
		sessions:   newSessionStore(opts.Config),
		login:      &loginGuard{},
		tls:        opts.TLS,
		templateFS: opts.Templates,
		staticFS:   opts.Static,
		imageFS:    opts.Images,
		devDir:     opts.DevDir,
		omlx:       opts.OMLX,
		monitor:    opts.Monitor,
		loads:      newLoadTracker(),
		runner:     host.Exec,
		svcWait:    60 * time.Second,
		svcTick:    500 * time.Millisecond,
		switchWait: 10 * time.Minute,
		svc:        newServiceState(),
	}
	if ws.omlx == nil {
		ws.omlx = omlx.NewCache(2 * time.Second)
	}
	if ws.home = opts.Home; ws.home == "" {
		ws.home, _ = os.UserHomeDir()
	}
	ws.lanHTTP.Store(true)
	if ws.store != nil {
		ws.loadLANHTTP()
	}
	ws.initTemplates()
	return ws
}

// newSessionStore builds the cookie store. The second key turns on AES
// encryption: with the hash key alone the cookie is only signed, so its
// contents — CSRF token, flash messages — are readable by anything that can
// see the cookie.
//
// With GW42_SESSION_KEY set, both keys are derived from it (one SHA-256 per
// key, domain-separated by suffix, so the two 32-byte keys never share bytes)
// and sessions survive a restart. Unset, the keys are random and a restart
// logs everyone out, as before.
func newSessionStore(cfg config.Config) *sessions.CookieStore {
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
	store := sessions.NewCookieStore(hashKey, blockKey)
	store.Options = &sessions.Options{
		MaxAge:   cfg.SessionTTL,
		HttpOnly: true,
		// Secure is decided per request in getSession: the same port
		// serves HTTPS and plain HTTP, and a Secure cookie set over plain
		// HTTP would be dropped, logging the admin out on every page.
		Path: "/",
		// Lax, set explicitly: the zero value of http.SameSite omits the
		// attribute entirely, which leaves the behaviour up to each browser's
		// default. Lax stops the cookie riding along on cross-site POSTs,
		// which is the CSRF vector, while still surviving ordinary top-level
		// navigation to the admin panel.
		SameSite: http.SameSiteLaxMode,
	}
	return store
}

// clientIP is the caller's address as the console logs it.
func (ws *Server) clientIP(r *http.Request) string {
	return httpx.ClientIP(r, ws.cfg.TrustedProxies)
}

// Assets registers the public image and stylesheet routes. They sit outside
// any session: the login page needs them before there is one.
func (ws *Server) Assets(r *mux.Router) {
	imgSub, _ := fs.Sub(ws.imageFS, "images")
	r.PathPrefix("/images/").Handler(
		http.StripPrefix("/images/", http.FileServer(http.FS(imgSub))),
	)
	// Browsers ask for /favicon.ico on their own (for JSON responses, say,
	// where no page links an icon). Serve the PNG there; browsers go by the
	// Content-Type, not the extension.
	r.Handle("/favicon.ico", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := fs.ReadFile(imgSub, "favicon.png")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		_, _ = w.Write(b)
	})).Methods("GET", "HEAD")

	staticSub, _ := fs.Sub(ws.assetFS(ws.staticFS), "static")
	staticHandler := http.StripPrefix("/static/", http.FileServer(http.FS(staticSub)))
	if ws.devDir != "" {
		// Make the browser re-fetch CSS/JS on every reload while editing.
		inner := staticHandler
		staticHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			inner.ServeHTTP(w, r)
		})
	}
	r.PathPrefix("/static/").Handler(staticHandler)
}

// Routes registers the console's pages and actions on r.
func (ws *Server) Routes(r *mux.Router) {
	// Public
	r.HandleFunc("/", ws.handleIndex).Methods("GET")
	r.HandleFunc("/trust", ws.handleTrust).Methods("GET")
	r.HandleFunc("/trust/gateway42-ca.pem", ws.handleTrustPEM).Methods("GET")
	r.HandleFunc("/trust/gateway42-ca.crt", ws.handleTrustDER).Methods("GET")
	r.HandleFunc("/trust/gateway42.mobileconfig", ws.handleTrustProfile).Methods("GET")
	r.HandleFunc("/admin", ws.handleAdminLogin).Methods("POST")
	r.HandleFunc("/logout", ws.handleLogout).Methods("POST")

	// Admin UI
	r.HandleFunc("/admin/panel", ws.handleAdminPanel).Methods("GET")
	r.HandleFunc("/admin/clients", ws.handleAdminClients).Methods("GET")
	r.HandleFunc("/admin/panel/live", ws.handleAdminPanelLive).Methods("GET")
	r.HandleFunc("/admin/engines", ws.handleEnginesPage).Methods("GET")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/overview", ws.handleEngineOverviewFragment).Methods("GET")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/overview.json", ws.handleEngineOverviewJSON).Methods("GET")
	r.HandleFunc("/admin/engines/models", ws.handleModelsTab).Methods("GET")
	r.HandleFunc("/admin/engines/usage", ws.handleUsageTab).Methods("GET")
	r.HandleFunc("/admin/engines/config", ws.handleConfigTab).Methods("GET")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/config", ws.handleConfigFragment).Methods("GET")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/config", ws.handleSaveConfig).Methods("POST")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/config/snapshots", ws.handleTakeSnapshot).Methods("POST")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/config/snapshots/{sid:[0-9]+}/diff", ws.handleSnapshotDiff).Methods("GET")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/config/snapshots/{sid:[0-9]+}/restore", ws.handleSnapshotRestore).Methods("POST")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/config/snapshots/{sid:[0-9]+}/delete", ws.handleSnapshotDelete).Methods("POST")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/config/{act:reload|clear-stats|clear-ssd-cache}", ws.handleConfigAction).Methods("POST")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/updates", ws.handleUpdates).Methods("GET")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/updates/check", ws.handleUpdateCheck).Methods("POST")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/updates/install", ws.handleUpdateInstall).Methods("POST")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/updates/daily", ws.handleUpdateDaily).Methods("POST")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/subkeys", ws.handleCreateSubKey).Methods("POST")
	r.HandleFunc("/admin/engines/service", ws.handleServiceTab).Methods("GET")
	r.HandleFunc("/admin/engines/add", ws.handleEngineAdd).Methods("GET")
	r.HandleFunc("/admin/engines/manage", ws.handleEnginesManage).Methods("GET")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/header", ws.handleEngineHeader).Methods("GET")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/service", ws.handleServiceStatus).Methods("GET")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/service/log", ws.handleServiceLog).Methods("GET")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/service/log/download", ws.handleServiceLogDownload).Methods("GET")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/service/{verb:[a-z]+}", ws.handleServiceAction).Methods("POST")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/image-model", ws.handleImageModelSwitch).Methods("POST")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/subkeys/{fp:[0-9a-f]{12}}/{act:rotate|delete}", ws.handleSubKeyAction).Methods("POST")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/usage", ws.handleUsageFragment).Methods("GET")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/models", ws.handleModelsFragment).Methods("GET")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/models/action", ws.handleModelAction).Methods("POST")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/models/storage", ws.handleModelsStorage).Methods("GET")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/models/settings", ws.handleModelSettings).Methods("GET")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/models/settings", ws.handleSaveModelSettings).Methods("POST")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/models/settings/reset", ws.handleResetModelSettings).Methods("POST")
	r.HandleFunc("/admin/system", ws.handleSystemPage).Methods("GET")
	r.HandleFunc("/admin/usage", ws.handleUsagePage).Methods("GET")
	r.HandleFunc("/admin/usage.csv", ws.handleUsageCSV).Methods("GET")
	r.HandleFunc("/admin/settings-page", ws.handleAdminSettingsPage).Methods("GET")
	r.HandleFunc("/admin/https/lan-http", ws.httpsAction(ws.handleHTTPSLANHTTP)).Methods("POST")
	r.HandleFunc("/admin/https/use-box", ws.httpsAction(ws.handleHTTPSUseBox)).Methods("POST")
	r.HandleFunc("/admin/https/regenerate-ca", ws.httpsAction(ws.handleHTTPSRegenerate)).Methods("POST")
	r.HandleFunc("/admin/https/names", ws.httpsAction(ws.handleHTTPSExtraNames)).Methods("POST")
	r.HandleFunc("/admin/https/csr", ws.httpsAction(ws.handleHTTPSCreateCSR)).Methods("POST")
	r.HandleFunc("/admin/https/csr", ws.handleHTTPSCSRDownload).Methods("GET")
	r.HandleFunc("/admin/https/csr/cancel", ws.httpsAction(ws.handleHTTPSCancelCSR)).Methods("POST")
	r.HandleFunc("/admin/https/install", ws.httpsAction(ws.handleHTTPSInstall)).Methods("POST")
	r.HandleFunc("/admin/engine-test", ws.handleEngineTest).Methods("GET")
	r.HandleFunc("/admin/engine-test-draft", ws.handleEngineTestDraft).Methods("POST")
	r.HandleFunc("/admin/omlx-download-stream", ws.handleOMLXDownloadStream).Methods("GET")
	r.HandleFunc("/admin/engines/{id:[0-9]+}/downloads", ws.handleOMLXDownloads).Methods("GET")
	r.HandleFunc("/admin/omlx-model-action", ws.handleOMLXModelAction).Methods("POST")
	r.HandleFunc("/admin/engine-settings", ws.handleEngineSettings).Methods("POST")
	r.HandleFunc("/admin/engine-remove", ws.handleRemoveEngine).Methods("POST")
	r.HandleFunc("/admin/omlx-search", ws.handleOMLXSearch).Methods("GET")
	r.HandleFunc("/admin/alert-settings", ws.handleAlertSettings).Methods("POST")
	r.HandleFunc("/admin/change-password", ws.handleChangePassword).Methods("POST")
	r.HandleFunc("/admin/help", ws.handleAdminHelp).Methods("GET")
	r.HandleFunc("/admin/logs", ws.handleAdminLogs).Methods("GET")
	r.HandleFunc("/admin/logs/data", ws.handleAdminLogsData).Methods("GET")
	r.HandleFunc("/admin/logs/system", ws.handleAdminSystemLogs).Methods("GET")
	r.HandleFunc("/admin/logs/system/export", ws.handleAdminSystemLogsExport).Methods("GET")
	r.HandleFunc("/admin/logs/system/reset", ws.handleAdminSystemLogsReset).Methods("POST")
	r.HandleFunc("/admin/export-logs", ws.handleExportAllLogs).Methods("GET")
	r.HandleFunc("/admin/reset-system", ws.handleResetSystem).Methods("POST")
	r.HandleFunc("/admin/reset/{uid:[0-9]+}", ws.handleAdminResetKey).Methods("POST")
	r.HandleFunc("/admin/update-rate-limit/{uid:[0-9]+}", ws.handleUpdateRateLimit).Methods("POST")
	r.HandleFunc("/admin/set-quota/{uid:[0-9]+}", ws.handleSetQuota).Methods("POST")

	r.HandleFunc("/register", ws.handleRegister).Methods("POST")
	r.HandleFunc("/toggle/{uid:[0-9]+}", ws.handleToggle).Methods("POST")
	r.HandleFunc("/admin/set-mcp/{uid:[0-9]+}", ws.handleSetMCP).Methods("POST")
	r.HandleFunc("/export/{uid:[0-9]+}", ws.handleExport).Methods("GET")
	r.HandleFunc("/admin/opencode-config/{uid:[0-9]+}", ws.handleOpenCodeConfig).Methods("GET")
	r.HandleFunc("/admin/desktop-config/{uid:[0-9]+}", ws.handleDesktopConfig).Methods("GET")
	r.HandleFunc("/confirm-delete/{uid:[0-9]+}", ws.handleConfirmDelete).Methods("GET")
	r.HandleFunc("/delete/{uid:[0-9]+}", ws.handleDelete).Methods("POST")
	r.HandleFunc("/users", ws.handleUsers).Methods("GET")
}
