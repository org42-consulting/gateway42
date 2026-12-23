// Gateway42 is a gateway in front of local model engines: an OpenAI- and
// Anthropic-compatible API for clients (internal/api) and an admin console for
// the operator (internal/web), over a SQLite store (internal/store) and a
// registry of upstream engines (internal/engine).
//
// This package only embeds the console's assets and wires the components
// together: configuration, logging, the store, the engines, both servers, the
// shared middleware chain, the background tasks and the HTTP server's
// lifecycle.
package main

import (
	"context"
	"embed"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"gateway42/internal/api"
	"gateway42/internal/auth"
	"gateway42/internal/boxtls"
	"gateway42/internal/config"
	"gateway42/internal/engine"
	"gateway42/internal/host"
	"gateway42/internal/httpx"
	"gateway42/internal/listen"
	"gateway42/internal/logging"
	"gateway42/internal/metrics"
	"gateway42/internal/monitor"
	"gateway42/internal/omlx"
	"gateway42/internal/store"
	"gateway42/internal/web"

	"github.com/gorilla/mux"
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

// ─────────────────────────────── Background tasks ─────────────────────────────

// keyCipher builds the cipher that keeps API keys readable for generated
// client configs: from GW42_KEY_ENCRYPTION_KEY, else from api_key.secret
// beside the database (created on first start). It returns nil, logging why,
// when neither works: keys are then stored as hashes only, as before, and the
// console cannot export them.
func keyCipher(cfg config.Config) *auth.KeyCipher {
	secret := []byte(cfg.KeyEncryptionKey)
	if len(secret) == 0 {
		dir := filepath.Dir(cfg.DBPath)
		path := filepath.Join(dir, "api_key.secret")
		// This runs before store.Open creates the database directory, so on
		// a first start it must create it itself (with store.Open's mode).
		var err error
		if err = os.MkdirAll(dir, 0755); err == nil {
			secret, err = auth.LoadOrCreateKeySecret(path)
		}
		if err != nil {
			slog.Error("API key encryption disabled: could not load key secret", "path", path, "err", err)
			return nil
		}
	}
	c, err := auth.NewKeyCipher(secret)
	if err != nil {
		slog.Error("API key encryption disabled", "err", err)
		return nil
	}
	return c
}

func startBackgroundTasks(st *store.Store, apiSrv *api.Server, retentionDays int) {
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

	if retentionDays > 0 {
		go func() {
			// Prune once at startup so a gateway that is restarted more often
			// than the interval still enforces retention, then hourly. Hourly
			// rather than daily keeps each sweep small: a day's backlog would
			// exceed the batch cap and spill to the next run anyway.
			runLogPrune(st, retentionDays)
			ticker := time.NewTicker(1 * time.Hour)
			defer ticker.Stop()
			for range ticker.C {
				runLogPrune(st, retentionDays)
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
func runLogPrune(st *store.Store, retentionDays int) {
	logs, requests, err := st.PruneLogs()
	if err != nil {
		slog.Error("log prune", "err", err)
		return
	}
	if logs > 0 || requests > 0 {
		slog.Info("log prune", "interaction_rows", logs, "request_rows", requests,
			"retention_days", retentionDays)
	}
}

// ─────────────────────────────── Router ───────────────────────────────────────

// setupRouter assembles every route: the console's public assets, the CORS
// preflight, the shared middleware chain, the console, the /v1 API and
// /metrics.
func setupRouter(apiSrv *api.Server, webSrv *web.Server, metricsToken string) *mux.Router {
	r := mux.NewRouter()

	// Static images and the stylesheet. Public: the login page needs them
	// before there is a session.
	webSrv.Assets(r)

	// CORS preflight
	r.PathPrefix("/v1/").Methods("OPTIONS").HandlerFunc(api.HandleCorsPreflight)

	r.Use(middlewareChain(apiSrv, webSrv)...)

	r.HandleFunc("/health", api.HandleHealth).Methods("GET")

	// The admin console.
	webSrv.Routes(r)

	// The /v1 API: OpenAI-compatible routes and the Anthropic Messages API.
	apiSrv.Routes(r)

	// Prometheus metrics (admin session required).
	r.Handle("/metrics", metrics.Handler(metricsToken, webSrv.IsAdmin)).Methods("GET")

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
// Next, the plain-HTTP policy: a redirect to HTTPS must happen before auth
// can answer 401 over plain HTTP. Below that: cors, then auth (so logging can read the user from context),
// then rate limiting (which needs the same user from context to know whose
// bucket to draw from), then CSRF (which must reject before any handler
// mutates state), then logging.
func middlewareChain(apiSrv *api.Server, webSrv *web.Server) []mux.MiddlewareFunc {
	return []mux.MiddlewareFunc{
		metrics.Middleware,
		httpx.Recovery(func(r *http.Request) { metrics.Panics.WithLabelValues(metrics.PathBucket(r.URL.Path)).Inc() }),
		webSrv.PlainHTTPPolicy,
		api.CORS,
		apiSrv.Auth,
		apiSrv.RateLimit,
		webSrv.CSRF,
		apiSrv.RequestLog,
	}
}

// ─────────────────────────────── Main ─────────────────────────────────────────

func main() {
	cfg := config.Load()

	// Logging
	syslogBuf := logging.NewBuffer()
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

	// DB
	st, err := store.Open(store.Options{
		DBPath:           cfg.DBPath,
		AdminPassword:    cfg.AdminPassword,
		MaxMsgLen:        cfg.MaxMsgLen,
		LogRetentionDays: cfg.LogRetentionDays,
		KeyCipher:        keyCipher(cfg),
	})
	if err != nil {
		slog.Error("Database initialization failed", "err", err)
		os.Exit(1)
	}

	// Engine cache (engines + their HTTP adapters). No engines configured yet
	// is not an error; one here means the list could not be read, so the
	// gateway starts with none rather than refusing to start.
	engines := engine.New(engine.Options{
		Settings:           st,
		Concurrency:        cfg.UpstreamConcurrency,
		UpstreamTimeoutSec: cfg.UpstreamTimeoutSec,
	})
	if n, err := engines.MigrateLegacy(); err != nil {
		slog.Error("could not migrate legacy engines", "err", err)
	} else if n > 0 {
		slog.Warn("legacy engines migrated", "count", n)
	}
	if err := engines.Reload(); err != nil {
		slog.Error("could not load engines on startup", "err", err)
	}
	// Pre-build the routing index off the startup path: without this the
	// first routed request after a restart pays for every engine's probe
	// synchronously (the route index's cold-start wait).
	go engines.RefreshRoutesAsync()

	// The /v1 API. The store tells its rate limiter when a user's limit
	// changes or the system is reset, so in-memory buckets follow suit.
	apiSrv := api.New(api.Options{Config: cfg, Store: st, Engines: engines})
	st.OnUserLimitsChanged = apiSrv.DropUserLimiter
	st.OnReset = apiSrv.ResetLimiters

	// HTTPS. Loaded before anything listens, so a TLS_CERT/TLS_KEY pair that
	// does not load (or a box CA that cannot be written) exits here with a
	// readable error instead of a crash loop after "listening".
	var tlsMgr *boxtls.Manager
	if cfg.TLS() {
		tlsMgr = boxtls.New(boxtls.Options{
			Dir:      cfg.TLSDir,
			EnvCert:  cfg.TLSCert,
			EnvKey:   cfg.TLSKey,
			Settings: st,
		})
		if err := tlsMgr.Load(); err != nil {
			slog.Error("HTTPS certificate unavailable", "err", err, "dir", cfg.TLSDir)
			os.Exit(1)
		}
		ts := tlsMgr.Status()
		slog.Info("HTTPS certificate loaded", "source", ts.Source, "names", ts.DNSNames, "ips", ts.IPs,
			"valid_until", ts.NotAfter.Format(time.DateOnly), "fingerprint", ts.Fingerprint)
	}

	// The monitor reads the engines and the Mac in the background for the
	// dashboard and the System page. It shares the oMLX overview cache with
	// the console, so a page and a tick never read oMLX twice in a row.
	omlxCache := omlx.NewCache(2 * time.Second)
	mon := monitor.New(monitor.Options{
		Sources:    monitor.NewSources(engines, omlxCache, host.Exec, st),
		Store:      st,
		Interval:   time.Duration(cfg.MonitorIntervalSec) * time.Second,
		SampleDays: cfg.MonitorRetentionDays,
	})

	// The admin console: its session store and templates.
	webSrv := web.New(web.Options{
		Config:    cfg,
		Store:     st,
		Engines:   engines,
		Logs:      syslogBuf,
		Templates: templateFS,
		Static:    staticFS,
		Images:    imageFS,
		DevDir:    os.Getenv("GW42_DEV_DIR"),
		OMLX:      omlxCache,
		Monitor:   mon,
		TLS:       tlsMgr,
	})

	// Background tasks
	startBackgroundTasks(st, apiSrv, cfg.LogRetentionDays)

	// Log writers (batched, async). Cancelling the context drains the
	// in-flight buffers and exits cleanly.
	metrics.SetQueueDepthSource(st.QueueDepth)
	writersCtx, writersCancel := context.WithCancel(context.Background())
	waitWriters := st.StartLogWriters(writersCtx)

	monCtx, monCancel := context.WithCancel(context.Background())
	monDone := make(chan struct{})
	go func() {
		defer close(monDone)
		mon.Run(monCtx)
	}()
	// The daily look for engine updates ends with the monitor.
	updDone := make(chan struct{})
	go func() {
		defer close(updDone)
		webSrv.RunUpdateChecks(monCtx)
	}()

	// Router
	router := setupRouter(apiSrv, webSrv, cfg.MetricsToken)

	srv := &http.Server{
		Addr:              "0.0.0.0:" + cfg.Port,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20, // 1 MiB
		// No WriteTimeout: SSE streaming responses can legitimately exceed any fixed bound.
	}
	if tlsMgr != nil {
		// Set for net/http's benefit: with TLSConfig advertising h2, Serve
		// enables HTTP/2 on the TLS connections the dual listener hands it.
		srv.TLSConfig = tlsMgr.TLSConfig()
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		slog.Error("cannot listen", "addr", srv.Addr, "err", err)
		os.Exit(1)
	}
	if tlsMgr != nil {
		// HTTPS and plain HTTP on one port: the listener tells them apart by
		// the first byte (see internal/listen).
		ln = listen.Dual(ln, srv.TLSConfig)
		go tlsMgr.Maintain(ctx)
	}
	listen.LogPlain(srv.Addr, tlsMgr != nil)

	serverErr := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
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
		// Stop the monitor before the writers drain and the store closes: a
		// tick still writing would find the database gone.
		monCancel()
		if !waitAtMost(monDone, 5*time.Second) {
			slog.Warn("monitor: the last check did not stop in time")
		}
		if !waitAtMost(updDone, 5*time.Second) {
			slog.Warn("engine updates: the last check did not stop in time")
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

// waitAtMost waits for done, at most d, and reports whether it came.
func waitAtMost(done <-chan struct{}, d time.Duration) bool {
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}
