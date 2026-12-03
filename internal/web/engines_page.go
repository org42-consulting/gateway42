package web

import (
	"context"
	"fmt"
	"gateway42/internal/engine"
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

// EnginesData holds data for the Engines page.
type EnginesData struct {
	BaseData
	Tabs     []engine.Config // oMLX engines only
	Selected int             // engine ID; 0 when there is no oMLX engine
	Overview *omlx.Overview  // nil when there is no oMLX engine
	Others   []OtherEngine
	Empty    string // empty-state message when there is no oMLX engine
}

func (ws *Server) handleEnginesPage(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if !ws.requirePasswordChanged(w, r) {
		return
	}
	data := EnginesData{BaseData: ws.newBaseData(w, r)}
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
		ws.renderPage(w, "engines", data)
		return
	}
	if data.Selected == 0 {
		data.Selected = data.Tabs[0].ID // an unknown or non-oMLX ?engine= falls back
	}
	if o, ok := ws.overviewFor(r.Context(), data.Selected); ok {
		data.Overview = &o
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
	if err := t.ExecuteTemplate(w, "engine-overview", &o); err != nil {
		slog.Error("template error", "page", "engine-overview", "err", err)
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
