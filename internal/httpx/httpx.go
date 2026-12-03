// Package httpx is Gateway42's shared HTTP plumbing: the status-recording
// response writer every middleware shares, panic recovery, JSON responses,
// and the client-IP resolver used for logging. It holds no gateway state.
package httpx

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"gateway42/internal/wire"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
)

// Recorder wraps an http.ResponseWriter to capture the status code for
// metrics and request logging, and to record whether the response has been
// committed. The commit flag is what lets the recovery middleware (httpx.Recovery) tell a panic it
// can still answer with a status code from one it can only append to.
type Recorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func NewRecorder(w http.ResponseWriter) *Recorder {
	return &Recorder{ResponseWriter: w, status: 200}
}

func (r *Recorder) WriteHeader(code int) {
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
func (r *Recorder) Write(b []byte) (int, error) {
	r.wrote = true
	return r.ResponseWriter.Write(b)
}

func (r *Recorder) Flush() {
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
func (r *Recorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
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
func (r *Recorder) ReadFrom(src io.Reader) (n int64, err error) {
	defer func() { r.wrote = true }()
	if rf, ok := r.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}
	return io.Copy(r.ResponseWriter, src)
}

// EnsureRecorder returns the Recorder already in play, or installs one.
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
func EnsureRecorder(w http.ResponseWriter) *Recorder {
	if rec, ok := w.(*Recorder); ok {
		return rec
	}
	return NewRecorder(w)
}

// PanicStatus reports the status the client will actually observe for a
// response that is unwinding a panic. writePanicResponse can only supply a
// status while nothing has been written; once the response is committed the
// status on the wire is already fixed and a panic can at most append to the
// body. Both the response and the request log read this, so the two cannot
// disagree about what the caller saw.
func PanicStatus(rec *Recorder) int {
	if rec.wrote {
		return rec.status
	}
	return http.StatusInternalServerError
}

// ClientIP extracts the caller's address for logging. It is log metadata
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
func ClientIP(r *http.Request, trustedProxies []string) string {
	if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
		entries := strings.Split(forwarded, ",")
		if len(trustedProxies) == 0 {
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
			if ip := net.ParseIP(entry); ip == nil || !ipInTrustedProxies(ip, trustedProxies) {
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

// Recovery returns middleware that turns a panic in any handler below it into
// a response instead of an abruptly closed connection. It runs inside the
// metrics middleware so that the status it writes is on the recorder before
// the metrics are read; see the ordering comment on middlewareChain in the
// gateway's main package.
//
// onPanic, when not nil, is told about each recovered panic. The gateway
// counts them there, separately from the status metric, because that metric
// cannot carry this: a panic mid-stream is honestly recorded as the 200 the
// client received, so without its own counter it is invisible to metrics.
func Recovery(onPanic func(*http.Request)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return recovery(next, onPanic)
	}
}

func recovery(next http.Handler, onPanic func(*http.Request)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := EnsureRecorder(w)
		defer func() {
			if err := recover(); err != nil {
				if onPanic != nil {
					onPanic(r)
				}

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
func writePanicResponse(rec *Recorder, r *http.Request) {
	switch {
	case !rec.wrote:
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			JSON(rec, http.StatusInternalServerError,
				internalErrorEnvelope())
			return
		}
		http.Error(rec, "Internal server error", http.StatusInternalServerError)

	case strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream"):
		if b, err := json.Marshal(internalErrorEnvelope()); err == nil {
			fmt.Fprintf(rec, "data: %s\n\n", b)
		}
		fmt.Fprint(rec, "data: [DONE]\n\n")
		rec.Flush()
	}
}

func JSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		// The status is already on the wire, so this cannot become an error
		// response. It is still worth a line, because unlike a plain Write this
		// also fails on values that cannot be marshalled at all — a bug in the
		// caller rather than a client that hung up.
		slog.Warn("json response encode", "status", status, "err", err)
	}
}

// internalErrorEnvelope is the OpenAI error body a recovered panic answers
// with on the /v1 surface: the same shape as every other /v1 error, so a
// client that reads err.error.message on a 429 does not crash on a 500.
func internalErrorEnvelope() *wire.ErrorResponse {
	return &wire.ErrorResponse{Error: wire.APIError{Message: "Internal server error", Type: "api_error"}}
}

// Status is the status code the response was (or will implicitly be) sent
// with: the first WriteHeader, or 200.
func (r *Recorder) Status() int { return r.status }

// Committed reports whether anything has been written, after which the status
// on the wire is fixed and a panic can at most append to the body.
func (r *Recorder) Committed() bool { return r.wrote }
