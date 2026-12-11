package web

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"log/slog"
	"net/http"
	"strings"
)

// CSRF protection for the cookie-authenticated admin UI.
//
// Scope: only session-cookie routes need this. The /v1/ API authenticates with
// an Authorization: Bearer header, which a cross-origin page cannot make the
// browser attach, so those routes are exempt — adding a token requirement there
// would break every OpenAI SDK client for no security gain.
//
// Defence is layered: SameSite=Lax on the session cookie (set in newSessionStore, server.go) stops
// the browser sending credentials on cross-site POSTs at all, and the token
// below catches anything that slips past — older browsers, and same-site
// subdomain attacks that SameSite does not cover.

const (
	csrfSessionKey = "csrf"
	csrfFormField  = "_csrf"
	csrfHeaderName = "X-CSRF-Token"
)

// csrfToken returns this session's CSRF token, minting and persisting one on
// first use. Safe to call on every page render; it only writes a cookie when
// the token is new.
func (ws *Server) csrfToken(w http.ResponseWriter, r *http.Request) string {
	sess := ws.getSession(r)
	if tok, ok := sess.Values[csrfSessionKey].(string); ok && tok != "" {
		return tok
	}

	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand failing is unrecoverable; emitting a guessable token
		// would be worse than emitting none, so fail closed. Every POST will
		// then be rejected until the process is restarted.
		slog.Error("csrf: crypto/rand failed", "err", err)
		return ""
	}
	tok := base64.RawURLEncoding.EncodeToString(b)

	sess.Values[csrfSessionKey] = tok
	if err := sess.Save(r, w); err != nil {
		slog.Error("csrf: session save", "err", err)
	}
	return tok
}

// CSRF rejects state-changing requests that do not carry the
// session's token. It must run before any handler that mutates state.
func (ws *Server) CSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !csrfProtected(r) {
			next.ServeHTTP(w, r)
			return
		}

		want, _ := ws.getSession(r).Values[csrfSessionKey].(string)
		got := r.Header.Get(csrfHeaderName)
		if got == "" {
			// ParseForm consumes the body. Every protected route here reads
			// form values anyway, and net/http caches the parsed result in
			// r.PostForm, so the handler's own ParseForm is a no-op.
			//
			// The error is deliberately dropped: a body we cannot parse yields
			// an empty token, and the constant-time compare below already
			// rejects that with a 403. Handling it here would only duplicate
			// that answer with a less specific status.
			_ = r.ParseForm()
			got = r.PostFormValue(csrfFormField)
		}

		if want == "" {
			// No token in the session means no session: the cookie expired
			// (a login page left open past SESSION_TIMEOUT, typically after a
			// forced logout) or a restart without GW42_SESSION_KEY made it
			// unreadable. The admin flag lives in the same cookie, so nothing
			// is authorised here either — this is a lapsed session, not a
			// forgery, and next is still never reached.
			slog.Info("csrf: request without a session", "path", r.URL.Path, "ip", ws.clientIP(r))
			if r.Header.Get(csrfHeaderName) != "" {
				// fetch() callers already send the operator to / on a 401;
				// a redirect would be followed silently into login HTML.
				http.Error(w, "Session expired; log in again", http.StatusUnauthorized)
				return
			}
			ws.addFlash(w, r, "error", "Your session expired. Please sign in again.")
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		if subtle.ConstantTimeCompare([]byte(want), []byte(got)) != 1 {
			slog.Warn("csrf: rejected request", "path", r.URL.Path, "ip", ws.clientIP(r))
			http.Error(w, "CSRF token missing or invalid — reload the page and retry.",
				http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// csrfQueryValid checks a token carried in the query string, for the one kind
// of state-changing admin request that cannot be a POST: a model pull, which
// streams its progress over EventSource, and EventSource only issues GETs.
//
// CSRF deliberately exempts GETs, and SameSite=Lax still sends the
// session cookie on a top-level cross-site navigation — so without this a link
// on any page the admin opens could start a multi-gigabyte download.
//
// A token in a URL is weaker than one in a body (it can land in history and
// proxy logs), but it is the same per-session token the forms already embed in
// the page, and the pull response is an event stream with no links to leak it
// through a Referer.
func (ws *Server) csrfQueryValid(r *http.Request) bool {
	want, _ := ws.getSession(r).Values[csrfSessionKey].(string)
	got := r.URL.Query().Get(csrfFormField)
	return want != "" && subtle.ConstantTimeCompare([]byte(want), []byte(got)) == 1
}

// csrfProtected reports whether a request must carry a token: state-changing
// methods on everything except the bearer-authenticated API surface.
func csrfProtected(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return false
	}
	return !strings.HasPrefix(r.URL.Path, "/v1/")
}
