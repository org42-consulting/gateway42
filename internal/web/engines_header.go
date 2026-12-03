package web

import (
	"gateway42/internal/host"
	"gateway42/internal/httpx"
	"gateway42/internal/omlx"
	"net/http"
	"strconv"

	"github.com/gorilla/mux"
)

// The engine header: status, a few live figures and the service controls,
// above every Engines tab (layout C,
// docs/superpowers/specs/2026-12-03-engines-layout-c-design.md). It loads
// after the page, so a slow launchctl probe never holds the page up.

// HeaderView is the engine header fragment.
type HeaderView struct {
	O     omlx.Overview
	Port  int
	Local bool        // the engine runs on this Mac: show the supervisor and controls
	Svc   ServiceView // Local only
}

// Answering reports whether oMLX answers at all (a rejected key still answers).
func (v HeaderView) Answering() bool { return v.O.State != omlx.StateDown }

func (ws *Server) handleEngineHeader(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
		return
	}
	id, _ := strconv.Atoi(mux.Vars(r)["id"])
	a := ws.engines.OMLXEngine(id)
	if a == nil {
		httpx.JSON(w, http.StatusNotFound, map[string]string{"error": "not an oMLX engine"})
		return
	}
	o, _ := ws.overviewFor(r.Context(), id)
	v := HeaderView{O: o, Port: portOf(a.Config().BaseURL), Local: host.IsLocalURL(a.Config().BaseURL)}
	if v.Local {
		v.Svc = ws.serviceView(r, id, v.Port)
		v.Svc.Up = v.Answering()
	}
	ws.renderFragment(w, "engine-head", &v)
}
