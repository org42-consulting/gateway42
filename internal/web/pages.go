package web

import (
	"encoding/json"
	"fmt"
	"gateway42/internal/engine"
	"gateway42/internal/store"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/gorilla/sessions"
)

// FlashMsg represents a flash message for UI notifications
type FlashMsg struct {
	Category string `json:"c"`
	Message  string `json:"m"`
}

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
	// OMLXTile is the "oMLX memory" key figure linking to the Engines page,
	// built within a short budget so a slow oMLX never holds up the page.
	OMLXTile OMLXTile
}

// SettingsData holds data for the settings page
type SettingsData struct {
	BaseData
	HTTPS *HTTPSView
}

// ClientsData holds data for the Clients page: the registered clients and the
// form that registers a new one.
type ClientsData struct {
	BaseData
	Users []store.User
	// ConnectURLs tells clients how to reach the gateway, derived from the
	// machine's network interfaces. Empty when no interface address could be
	// derived; the template falls back to PublicBaseURL, the address the
	// admin's browser used to reach the dashboard.
	ConnectURLs   []connectURL
	PublicBaseURL string
}

// LogsData holds data for the logs page
type LogsData struct {
	BaseData
	Search string
}

// HelpData holds data for the help page
type HelpData struct {
	BaseData
	PublicURL string // the gateway as this browser reached it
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

const sessionName = "gw42_session"

func (ws *Server) getSession(r *http.Request) *sessions.Session {
	sess, _ := ws.sessions.Get(r, sessionName)
	// HTTPS and plain HTTP share a port: mark the cookie Secure only when
	// this request came over HTTPS, or a plain-HTTP login would never stick.
	sess.Options.Secure = requestIsHTTPS(r)
	return sess
}

func (ws *Server) IsAdmin(r *http.Request) bool {
	sess := ws.getSession(r)
	v, _ := sess.Values["admin"].(bool)
	return v
}

// newBaseData assembles the fields every rendered page needs. Going through one
// constructor is what guarantees a CSRF token reaches every template — a page
// that built BaseData by hand would render forms that the middleware then
// rejects. It consumes flashes, so call it exactly once per response.
func (ws *Server) newBaseData(w http.ResponseWriter, r *http.Request) BaseData {
	bd := BaseData{
		Flashes:     consumeFlashes(w, r, ws.getSession(r)),
		CurrentPath: r.URL.Path,
		CSRFToken:   ws.csrfToken(w, r),
	}
	// Admin pages only: the login page must not be a way for anonymous
	// visitors to trigger probes against the upstream engines.
	if ws.IsAdmin(r) {
		bd.NavEngines = ws.engines.NavEngines()
	}
	return bd
}

func (ws *Server) addFlash(w http.ResponseWriter, r *http.Request, category, message string) {
	sess := ws.getSession(r)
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

var templateFuncs = template.FuncMap{
	"hasPrefix":  strings.HasPrefix,
	"humanNum":   humanNum,
	"bytes":      engine.FormatBytes,
	"dur":        humanDuration,
	"pctOf":      pctOf,
	"jsonAttr":   jsonAttr,
	"fmtVal":     fmtVal,
	"int64ToInt": func(n int64) int { return int(n) },
}

// standalonePages render without base.html: the login page, and the public
// trust page, which must work on a device with no internet (no CDN assets).
var standalonePages = map[string]bool{"login": true, "trust": true}

// pageTemplates is every page rendered inside base.html.
var pageTemplates = []string{"dashboard", "clients", "settings", "logs", "help", "confirm_delete", "api_key", "engines"}

// assetFS returns the tree holding templates/ and static/: the checkout on
// disk in dev mode, else the copy embedded in the binary.
func (ws *Server) assetFS(embedded fs.FS) fs.FS {
	if ws.devDir != "" {
		return os.DirFS(ws.devDir)
	}
	return embedded
}

// parsePage parses one page's templates from fsys.
func parsePage(fsys fs.FS, page string) (*template.Template, error) {
	files := []string{"templates/base.html", "templates/" + page + ".html"}
	if standalonePages[page] {
		files = files[1:]
	}
	return template.New("").Funcs(templateFuncs).ParseFS(fsys, files...)
}

func (ws *Server) initTemplates() {
	ws.tmpls = make(map[string]*template.Template)
	for _, page := range append([]string{"login", "trust"}, pageTemplates...) {
		ws.tmpls[page] = template.Must(parsePage(ws.assetFS(ws.templateFS), page))
	}
}

func (ws *Server) renderPage(w http.ResponseWriter, page string, data interface{}) {
	t, ok := ws.tmpls[page]
	if !ok {
		http.Error(w, "template not found: "+page, 500)
		return
	}
	if ws.devDir != "" {
		// Fresh parse into a local, so the shared map is never written
		// while other requests read it. A syntax error shows in the page.
		fresh, err := parsePage(ws.assetFS(ws.templateFS), page)
		if err != nil {
			http.Error(w, "template parse error: "+err.Error(), 500)
			return
		}
		t = fresh
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	name := "base.html"
	if standalonePages[page] {
		name = page + ".html"
	}
	if err := t.ExecuteTemplate(w, name, data); err != nil {
		slog.Error("template error", "page", page, "err", err)
	}
}
