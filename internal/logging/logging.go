// Package logging sets up Gateway42's application log: the text log on
// stderr (and LOG_FILE), the in-memory ring buffer the admin console's System
// Logs tab reads, and the handler that stamps each line with its request id.
package logging

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Entry represents an entry in the system log
type Entry struct {
	TS    string `json:"ts"`
	Level string `json:"level"`
	Name  string `json:"name"`
	Msg   string `json:"msg"`
}

const maxEntries = 500

type Buffer struct {
	mu  sync.RWMutex
	buf []Entry
}

func NewBuffer() *Buffer {
	return &Buffer{buf: make([]Entry, 0, maxEntries)}
}

func (s *Buffer) Add(e Entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.buf) >= maxEntries {
		s.buf = s.buf[1:]
	}
	s.buf = append(s.buf, e)
}

func (s *Buffer) Entries() []Entry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := make([]Entry, len(s.buf))
	copy(cp, s.buf)
	return cp
}

func (s *Buffer) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf = s.buf[:0]
}

// bufferHandler is a slog.Handler that feeds records into Buffer.
type bufferHandler struct {
	buf   *Buffer
	level slog.Level
}

func (h *bufferHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.level
}

func (h *bufferHandler) Handle(_ context.Context, r slog.Record) error {
	h.buf.Add(Entry{
		TS:    r.Time.UTC().Format("2006-01-02T15:04:05"),
		Level: r.Level.String(),
		Name:  "gateway42",
		Msg:   r.Message,
	})
	return nil
}

func (h *bufferHandler) WithAttrs(_ []slog.Attr) slog.Handler { return h }

func (h *bufferHandler) WithGroup(_ string) slog.Handler { return h }

// multiHandler fans out to two slog.Handlers.
type multiHandler struct{ a, b slog.Handler }

func (m *multiHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return m.a.Enabled(ctx, level) || m.b.Enabled(ctx, level)
}

func (m *multiHandler) Handle(ctx context.Context, r slog.Record) error {
	if m.a.Enabled(ctx, r.Level) {
		_ = m.a.Handle(ctx, r)
	}
	if m.b.Enabled(ctx, r.Level) {
		_ = m.b.Handle(ctx, r)
	}
	return nil
}

func (m *multiHandler) WithAttrs(a []slog.Attr) slog.Handler {
	return &multiHandler{m.a.WithAttrs(a), m.b.WithAttrs(a)}
}

func (m *multiHandler) WithGroup(name string) slog.Handler {
	return &multiHandler{m.a.WithGroup(name), m.b.WithGroup(name)}
}

// slogRequestIDKey is the context key the request-log middleware (api.Server.RequestLog) stores the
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

// ParseLevel maps LOG_LEVEL onto a slog level. WARNING is accepted
// alongside WARN because the documented values follow Python's logging names.
// ok is false for anything unrecognised, which falls back to INFO.
func ParseLevel(s string) (level slog.Level, ok bool) {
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

// OpenOutput returns the writer the text log goes to: stderr, plus the file
// at path when one is configured.
//
// The file is skipped when stderr already *is* that file. install.sh points
// both launchd's StandardErrorPath and LOG_FILE at the same log, and writing
// to it twice would double every line. The returned close func is always safe
// to call. A file that cannot be opened is reported, not fatal: losing the
// file copy is better than refusing to start.
func OpenOutput(path string) (out io.Writer, closeFn func(), err error) {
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

// NewHandler assembles the application log handler: text to out, the same
// records into buf for the System Logs tab, both at level and above. The
// request-id wrapper is outermost so every log line — text and buffer alike —
// joins to its audit row by the same key.
func NewHandler(out io.Writer, buf *Buffer, level slog.Level) slog.Handler {
	textH := slog.NewTextHandler(out, &slog.HandlerOptions{Level: level})
	bufH := &bufferHandler{buf: buf, level: level}
	return &requestIDHandler{inner: &multiHandler{a: textH, b: bufH}}
}

// WithRequestID returns ctx carrying a request id, which every record logged
// with it then carries as request_id.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, slogRequestIDKey{}, id)
}
