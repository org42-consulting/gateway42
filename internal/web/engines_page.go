package web

import (
	"context"
	"fmt"
	"gateway42/internal/engine"
	"gateway42/internal/host"
	"gateway42/internal/httpx"
	"gateway42/internal/omlx"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/gorilla/mux"
)

// The Engines page: live load and memory of each engine (phase 1 of the
// oMLX control plane, docs/superpowers/specs/2026-12-03-omlx-control-plane-design.md).
// The engines are chips at the top of the selected engine's card; every tab is
// about that engine (docs/superpowers/specs/2026-12-18-engines-chip-strip-design.md).
// oMLX engines get every tab; other OpenAI-compatible engines get Settings and
// the Overview, read from the routes they share (omlx.CompatSnapshot).

// overviewBudget bounds how long a page or fragment waits on an engine. Snapshot
// bounds each call to 2s on its own; this is the backstop for the request.
const overviewBudget = 3 * time.Second

// EngineItem is one engine as the page shows it. It has no API key on
// purpose: a template cannot leak what it is not given.
type EngineItem struct {
	ID      int
	Name    string
	Type    string // one of engine.Kinds
	Kind    engine.Kind
	BaseURL string
	State   string // the chip's: running, down, auth, starting, stopped or unknown
	Brief   string // the chip's status line, in the Dashboard's words
	Href    string // the current tab for this engine, or the nearest it has
	Local   bool   // runs on this Mac
	Usable  bool   // has an adapter; without one only Settings works
}

// TypeLabel is the engine's type in words.
func (e EngineItem) TypeLabel() string { return e.Kind.Label }

// OMLX reports an oMLX engine: its server settings, sub-keys, snapshots and
// maintenance are oMLX's admin API.
func (e EngineItem) OMLX() bool { return e.Type == engine.TypeOMLX }

// Address is the host and port of the engine's base URL.
func (e EngineItem) Address() string {
	if u, err := url.Parse(e.BaseURL); err == nil && u.Host != "" {
		return u.Host
	}
	return e.BaseURL
}

// HasTab reports whether the engine has tab: Settings always, the others as
// its kind says when it has an adapter. Host & logs also needs the engine on
// this Mac.
func (e EngineItem) HasTab(tab string) bool {
	if tab == "config" {
		return true
	}
	if !e.Usable || !slices.Contains(e.Kind.Tabs, tab) {
		return false
	}
	return tab != "service" || (e.Local && e.Kind.Service != nil)
}

// tabHref is the address of tab for the engine, or of the nearest tab it has.
func (e EngineItem) tabHref(tab string) string {
	switch {
	case !e.Usable:
		return engineSettingsPage(e.ID)
	case tab == "overview" || !e.HasTab(tab):
		return engineOverviewPage(e.ID)
	}
	return enginesPage + "/" + tab + "?engine=" + strconv.Itoa(e.ID)
}

// EnginesData holds data for the Engines page: the engine list, and the
// selected engine with one of its tabs, or the form that adds an engine.
type EnginesData struct {
	BaseData
	Tab         string           // "overview", "models", "usage", "config", "service" or "add"
	Engines     []EngineItem     // the list: every configured engine
	Selected    int              // engine ID; 0 when adding or when there is no engine
	Engine      EngineItem       // the selected engine; zero when Selected is 0
	Overview    *OverviewView    // Overview tab
	Models      *ModelsView      // Models tab
	ImageModels *ImageModelsView // Models tab of an image engine
	Usage       *UsageView       // Usage tab
	Renders     *RenderUsage     // Usage tab of an image engine
}

// enginesPageData builds what every address of the Engines page shares: the
// engine list and the selected engine (the first in the list when ?engine= is
// missing or unknown). With no engine at all, every address shows the add
// form. Asked for a tab the engine does not have, it redirects to the nearest
// one. ok is false when it already answered (no admin session, the password
// must be changed, or that redirect).
func (ws *Server) enginesPageData(w http.ResponseWriter, r *http.Request, tab string) (EnginesData, bool) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return EnginesData{}, false
	}
	if !ws.requirePasswordChanged(w, r) {
		return EnginesData{}, false
	}
	data := EnginesData{Tab: tab}
	want, _ := strconv.Atoi(r.URL.Query().Get("engine"))
	cards := ws.engineCards(time.Now())
	for _, c := range ws.engines.Configs() {
		chip := chipFor(cards, c.ID)
		e := EngineItem{ID: c.ID, Name: c.Name, Type: c.Type, Kind: engine.KindOf(c.Type), BaseURL: c.BaseURL, State: chip.State, Brief: chip.Brief,
			Local: host.IsLocalURL(c.BaseURL), Usable: ws.engineAdapter(c.ID) != nil}
		e.Href = e.tabHref(tab)
		data.Engines = append(data.Engines, e)
	}
	if len(data.Engines) == 0 {
		data.Tab = "add"
	}
	if data.Tab != "add" {
		data.Engine = data.Engines[0]
		for _, e := range data.Engines {
			if e.ID == want {
				data.Engine = e
			}
		}
		data.Selected = data.Engine.ID
		if !data.Engine.HasTab(tab) {
			http.Redirect(w, r, data.Engine.Href, http.StatusFound)
			return EnginesData{}, false
		}
	}
	// After the redirect: newBaseData consumes the flashes, which belong on
	// the page that is shown.
	data.BaseData = ws.newBaseData(w, r)
	return data, true
}

// engineAdapter returns engine id's adapter when it speaks the OpenAI API
// (oMLX or not), else nil.
func (ws *Server) engineAdapter(id int) *engine.OpenAICompatAdapter {
	if id <= 0 {
		return nil
	}
	a, _ := ws.engines.Adapter(id).(*engine.OpenAICompatAdapter)
	return a
}

func (ws *Server) handleEnginesPage(w http.ResponseWriter, r *http.Request) {
	data, ok := ws.enginesPageData(w, r, "overview")
	if !ok {
		return
	}
	if data.Selected != 0 {
		if o, ok := ws.overviewFor(r.Context(), data.Selected); ok {
			data.Overview = ws.overviewView(o)
		}
	}
	ws.renderPage(w, "engines", data)
}

// overviewFor returns engine id's live overview; ok is false when id is not
// an OpenAI-compatible engine.
func (ws *Server) overviewFor(ctx context.Context, id int) (omlx.Overview, bool) {
	a := ws.engineAdapter(id)
	if a == nil {
		return omlx.Overview{}, false
	}
	name := ""
	for _, e := range ws.engines.Configs() {
		if e.ID == id {
			name = e.Name
		}
	}
	ctx, cancel := context.WithTimeout(ctx, overviewBudget)
	defer cancel()
	return ws.omlx.Get(ctx, id, name, a), true
}

// overviewRequest resolves an overview route's engine, answering 401 or 404
// itself when it cannot.
func (ws *Server) overviewRequest(w http.ResponseWriter, r *http.Request) (omlx.Overview, bool) {
	if !ws.IsAdmin(r) {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
		return omlx.Overview{}, false
	}
	id, _ := strconv.Atoi(mux.Vars(r)["id"])
	o, ok := ws.overviewFor(r.Context(), id)
	if !ok {
		httpx.JSON(w, http.StatusNotFound, map[string]string{"error": "no such engine"})
	}
	return o, ok
}

// handleEngineOverviewJSON serves an oMLX engine's overview as JSON.
func (ws *Server) handleEngineOverviewJSON(w http.ResponseWriter, r *http.Request) {
	if o, ok := ws.overviewRequest(w, r); ok {
		httpx.JSON(w, http.StatusOK, o)
	}
}

// handleEngineOverviewFragment serves the overview section alone, as the
// Engines page renders it, for the page's auto-refresh to swap in.
func (ws *Server) handleEngineOverviewFragment(w http.ResponseWriter, r *http.Request) {
	o, ok := ws.overviewRequest(w, r)
	if !ok {
		return
	}
	ws.renderFragment(w, "engine-overview", ws.overviewView(o))
}

// renderFragment renders one named block of the engines template on its own,
// for the tabs' in-place refreshes.
func (ws *Server) renderFragment(w http.ResponseWriter, name string, data any) {
	ws.renderPageFragment(w, "engines", name, data)
}

// renderPageFragment renders one named template of a page alone, for a script
// that swaps it into the open page.
func (ws *Server) renderPageFragment(w http.ResponseWriter, page, name string, data any) {
	t := ws.tmpls[page]
	if ws.devDir != "" {
		fresh, err := parsePage(ws.assetFS(ws.templateFS), page)
		if err != nil {
			http.Error(w, "template parse error: "+err.Error(), 500)
			return
		}
		t = fresh
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := t.ExecuteTemplate(w, name, data); err != nil {
		slog.Error("template error", "block", name, "err", err)
	}
}

// humanDuration renders seconds as the two largest units: "3d 4h", "4h 12m",
// "4m", "12s".
func humanDuration(sec float64) string {
	s := int64(sec)
	d, h, m := s/86400, s%86400/3600, s%3600/60
	switch {
	case d > 0:
		return fmt.Sprintf("%dd %dh", d, h)
	case h > 0:
		return fmt.Sprintf("%dh %dm", h, m)
	case m > 0:
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%ds", s)
}

// pctOf is part as a whole percentage of total, capped at 100; 0 when total
// is unknown.
func pctOf(part, total int64) int64 {
	if total <= 0 {
		return 0
	}
	return min(part*100/total, 100)
}
