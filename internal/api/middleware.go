package api

import (
	"context"
	"gateway42/internal/httpx"
	"gateway42/internal/logging"
	"gateway42/internal/metrics"
	"gateway42/internal/reqlog"
	"gateway42/internal/store"
	"net/http"
	"strings"
	"time"
)

var corsHeaders = map[string]string{
	"Access-Control-Allow-Origin":  "*",
	"Access-Control-Allow-Methods": "GET, POST, OPTIONS",
	"Access-Control-Allow-Headers": "Authorization, Content-Type, X-Api-Key, Anthropic-Version, Anthropic-Beta",
	"Access-Control-Max-Age":       "86400",
}

// userCtxKey is the context key under which the authenticated store.User is stored
// by Auth. Handlers retrieve via userFromContext.
type userCtxKey struct{}

func userFromContext(r *http.Request) *store.User {
	u, _ := r.Context().Value(userCtxKey{}).(*store.User)
	return u
}

// Auth resolves the Bearer-token user once for /v1/* routes and
// stores it in the request context. Downstream handlers and the request
// logger read it back from context instead of re-resolving — halving DB/cache
// lookups on the hot path.
func (srv *Server) Auth(next http.Handler) http.Handler {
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
		u, err := srv.store.UserByAPIKey(key)
		if err != nil || u == nil || u.Status != "active" {
			writeErr(w, http.StatusUnauthorized, "Invalid API key", "authentication_error")
			return
		}
		ctx := context.WithValue(r.Context(), userCtxKey{}, u)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RateLimit enforces the caller's per-minute limit for every /v1/*
// route, so a client over its limit is turned away before it reaches a
// handler — including /v1/models, which previously had no inline check and
// was the one /v1 endpoint a client could hammer for free.
//
// It sits after Auth in the chain and reads the user from the
// context that middleware installed: there is nothing to rate-limit when the
// user is absent, because auth has already answered (a /v1/ request without
// a valid key never passes Auth). The error envelope follows
// the path exactly as Auth picks its writer: Anthropic clients
// read error.type to decide how to react.
//
// No Retry-After header: the token bucket refills gradually across the
// minute rather than resetting at a known instant, so any single value
// would be a guess. A client that backs off briefly will find room; telling
// it a specific time it cannot be true would be worse.
func (srv *Server) RateLimit(next http.Handler) http.Handler {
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
		if !srv.limiter.Allow(user.ID, user.RateLimit) {
			// Same counter the inline checks fed before the middleware took
			// over, so /metrics does not show a gap in the move.
			metrics.RateLimited.Inc()
			srv.audit.CountRateLimited(user.Name, time.Now())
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

func (srv *Server) RequestLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/") {
			next.ServeHTTP(w, r)
			return
		}

		detail, r := reqlog.New(r)
		// The client sees the same id the audit row stores, so an error it
		// displays traces to exactly one row: search the id on the Logs page.
		w.Header().Set("X-Request-ID", detail.ID)
		// Same id into the log context: app-log lines emitted with this
		// request's context pick it up via logging.WithRequestID, so a line and
		// the audit row it belongs to share one join key.
		r = r.WithContext(logging.WithRequestID(r.Context(), detail.ID))

		rec := httpx.EnsureRecorder(w)

		// Deferred, so a panic below still produces an audit row. This layer sits
		// inside the recovery middleware (httpx.Recovery), so at this point the 500 has not been written
		// yet — httpx.PanicStatus supplies the status recovery is about to present,
		// rather than the 200 the recorder still holds.
		panicking := true
		defer func() {
			detail.Duration = time.Since(detail.Start)
			status := rec.Status()
			if panicking {
				status = httpx.PanicStatus(rec)
			}

			var userName string
			if u := userFromContext(r); u != nil {
				userName = u.Name
			}

			// Non-blocking: enqueueRequestLog drops on overflow rather than
			// spawning unbounded goroutines.
			srv.audit.InsertRequestLog(r.Method, r.URL.Path, srv.clientIP(r), userName, status, detail)
		}()

		next.ServeHTTP(rec, r)
		panicking = false
	})
}

func CORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			for k, v := range corsHeaders {
				w.Header().Set(k, v)
			}
		}
		next.ServeHTTP(w, r)
	})
}
