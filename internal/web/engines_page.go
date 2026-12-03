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
	"strconv"
	"time"

	"github.com/gorilla/mux"
)

// The Engines page: live load and memory of each oMLX engine (phase 1 of the
// oMLX control plane, docs/superpowers/specs/2026-12-03-omlx-control-plane-design.md).

// overviewBudget bounds how long a page or fragment waits on oMLX. Snapshot
// bounds each call to 2s on its own; this is the backstop for the request.
const overviewBudget = 3 * time.Second

// OtherEngine is a non-oMLX engine, listed on the Engines page by up/down only.
type OtherEngine struct {
	Name, Type string
	Up         bool
}

// EnginesData holds data for the Engines page and its tabs.
type EnginesData struct {
	BaseData
	Tab      string          // "overview", "models", "usage", "config" or "service"
	Tabs     []engine.Config // oMLX engines only
	Selected int             // engine ID; 0 when there is no oMLX engine
	Overview *omlx.Overview  // Overview tab; nil when there is no oMLX engine
	Models   *ModelsView     // Models tab
	Usage    *UsageView      // Usage tab
	Others   []OtherEngine
	Empty    string // empty-state message when there is no oMLX engine
	Local    bool   // the selected engine runs on this Mac (Service tab)
}

// TabPath is the address of the current tab, which the engine tabs keep.
func (d EnginesData) TabPath() string {
	switch d.Tab {
	case "models":
		return "/admin/engines/models"
	case "usage":
		return "/admin/engines/usage"
	case "config":
		return "/admin/engines/config"
	case "service":
		return "/admin/engines/service"
	}
	return "/admin/engines"
}

// enginesPageData builds what every Engines tab shares: the oMLX engine
// tabs, the selected engine (an unknown or non-oMLX ?engine= falls back to
// the first), the other engines and the empty state. ok is false when it
// already answered (no admin session, or the password must be changed).
func (ws *Server) enginesPageData(w http.ResponseWriter, r *http.Request, tab string) (EnginesData, bool) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return EnginesData{}, false
	}
	if !ws.requirePasswordChanged(w, r) {
		return EnginesData{}, false
	}
	data := EnginesData{BaseData: ws.newBaseData(w, r), Tab: tab}
	want, _ := strconv.Atoi(r.URL.Query().Get("engine"))
	snap, _ := ws.engines.ProbeSnapshot()
	for _, e := range ws.engines.Configs() {
		if e.Type != engine.TypeOMLX {
			data.Others = append(data.Others, OtherEngine{Name: e.Name, Type: e.Type, Up: snap[e.ID].Status})
			continue
		}
		data.Tabs = append(data.Tabs, e)
		if e.ID == want {
			data.Selected = e.ID
		}
	}
	if len(data.Tabs) == 0 {
		data.Empty = ws.engines.NoOMLXEngineError("No oMLX engine configured. Add one in Settings → Engines.")
	} else if data.Selected == 0 {
		data.Selected = data.Tabs[0].ID
	}
	for _, e := range data.Tabs {
		if e.ID == data.Selected {
			data.Local = host.IsLocalURL(e.BaseURL)
		}
	}
	return data, true
}

func (ws *Server) handleEnginesPage(w http.ResponseWriter, r *http.Request) {
	data, ok := ws.enginesPageData(w, r, "overview")
	if !ok {
		return
	}
	if data.Selected != 0 {
		if o, ok := ws.overviewFor(r.Context(), data.Selected); ok {
			data.Overview = &o
		}
	}
	ws.renderPage(w, "engines", data)
}

// overviewFor returns oMLX engine id's live overview; ok is false when id is
// not an oMLX engine.
func (ws *Server) overviewFor(ctx context.Context, id int) (omlx.Overview, bool) {
	if id <= 0 {
		return omlx.Overview{}, false
	}
	a := ws.engines.OMLXEngine(id)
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
		httpx.JSON(w, http.StatusNotFound, map[string]string{"error": "not an oMLX engine"})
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
	ws.renderFragment(w, "engine-overview", &o)
}

// renderFragment renders one named block of the engines template on its own,
// for the tabs' in-place refreshes.
func (ws *Server) renderFragment(w http.ResponseWriter, name string, data any) {
	t := ws.tmpls["engines"]
	if ws.devDir != "" {
		fresh, err := parsePage(ws.assetFS(ws.templateFS), "engines")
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
