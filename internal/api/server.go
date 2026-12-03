// Package api serves Gateway42's client-facing API under /v1: the
// OpenAI-compatible routes (models, chat completions, embeddings, the
// relayed MCP endpoints and the passthrough paths) and the Anthropic Messages
// API that Claude Code and the Anthropic SDKs speak. It authenticates callers
// by API key, rate-limits them, routes each completion to an engine and
// writes the audit and request logs.
//
// A Server holds everything those handlers need. main creates one, installs
// its middlewares in the shared chain and registers its routes.
package api

import (
	"net/http"

	"gateway42/internal/config"
	"gateway42/internal/engine"
	"gateway42/internal/httpx"
	"gateway42/internal/ratelimit"
	"gateway42/internal/store"

	"github.com/gorilla/mux"
)

// Options are a Server's dependencies.
type Options struct {
	Config  config.Config
	Store   *store.Store
	Engines *engine.Registry
	// Audit receives the interaction and request log rows. Nil means Store.
	Audit AuditLogger
	// Limiter enforces each user's per-minute limit. Nil means a fresh
	// in-memory token bucket.
	Limiter ratelimit.RateLimiter
}

// Server is the /v1 API.
type Server struct {
	cfg     config.Config
	store   *store.Store
	engines *engine.Registry
	audit   AuditLogger
	limiter ratelimit.RateLimiter
}

// New returns a Server for opts.
func New(opts Options) *Server {
	srv := &Server{
		cfg:     opts.Config,
		store:   opts.Store,
		engines: opts.Engines,
		audit:   opts.Audit,
		limiter: opts.Limiter,
	}
	if srv.audit == nil && opts.Store != nil {
		srv.audit = opts.Store
	}
	if srv.limiter == nil {
		srv.limiter = ratelimit.NewTokenBucketLimiter()
	}
	return srv
}

// clientIP is the caller's address as the request log records it.
func (srv *Server) clientIP(r *http.Request) string {
	return httpx.ClientIP(r, srv.cfg.TrustedProxies)
}

// Routes registers the OpenAI-compatible and Anthropic routes on r. The CORS
// preflight (HandleCorsPreflight) and /health (HandleHealth) are registered by
// the caller, which decides where they sit among its other routes.
func (srv *Server) Routes(r *mux.Router) {
	// OpenAI-compatible API
	r.HandleFunc("/v1/models", srv.handleListModels).Methods("GET")
	r.HandleFunc("/v1/whoami", handleWhoami).Methods("GET")
	r.HandleFunc("/v1/chat/completions", srv.handleChatCompletions).Methods("POST")
	r.HandleFunc("/v1/embeddings", srv.handleEmbeddings).Methods("POST")
	r.HandleFunc("/v1/mcp/tools", srv.handleMCPTools).Methods("GET")
	r.HandleFunc("/v1/mcp/servers", srv.handleMCPServers).Methods("GET")
	r.HandleFunc("/v1/mcp/execute", srv.handleMCPExecute).Methods("POST")
	for _, p := range passthroughPaths {
		r.HandleFunc(p, srv.handlePassthrough).Methods("POST")
	}

	// Anthropic Messages API (Claude Code, Anthropic SDKs)
	r.HandleFunc("/v1/messages", srv.handleMessages).Methods("POST")
	r.HandleFunc("/v1/messages/count_tokens", srv.handleCountTokens).Methods("POST")
}
