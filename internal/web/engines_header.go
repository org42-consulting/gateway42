package web

import (
	"gateway42/internal/engine"
	"gateway42/internal/host"
	"gateway42/internal/httpx"
	"gateway42/internal/omlx"
	"net/http"
	"strconv"

	"github.com/gorilla/mux"
)

// The engine header: status, version, uptime and the service controls, above
// every tab. It loads after the page, so a slow launchctl probe never holds
// the page up. It also carries every engine's state for the engine list, so
// the list stays current and never disagrees with the header.

// HeaderView is the engine header fragment.
type HeaderView struct {
	O     omlx.Overview
	List  []engine.NavEngine // the engine list's states
	Port  int
	Local bool        // the engine runs on this Mac: show the supervisor and controls
	Svc   ServiceView // Local only
	// What Stop and Restart take away, shown before they run. Set when there
	// is a supervisor to run them.
	StopCost, RestartCost []string
}

// Answering reports whether the engine answers at all (a rejected key still answers).
func (v HeaderView) Answering() bool { return v.O.State != omlx.StateDown }

// Starting is the chip while a start ("Starting") or a model switch
// ("Switching") runs and the engine does not answer yet; "" otherwise.
func (v HeaderView) Starting() string {
	j := v.Svc.Job
	switch {
	case !v.Local || j == nil || j.State != "running" || v.Answering():
		return ""
	case j.Model != "":
		return "Switching"
	}
	return "Starting"
}

func (ws *Server) handleEngineHeader(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
		return
	}
	id, _ := strconv.Atoi(mux.Vars(r)["id"])
	a := ws.engineAdapter(id)
	if a == nil {
		httpx.JSON(w, http.StatusNotFound, map[string]string{"error": "no such engine"})
		return
	}
	o, _ := ws.overviewFor(r.Context(), id)
	// The supervisor and its controls are for a kind gateway42 runs: another
	// engine on this Mac gets the figures only.
	local := engine.KindOf(a.Config().Type).Service != nil && host.IsLocalURL(a.Config().BaseURL)
	v := HeaderView{O: o, List: ws.listStates(o), Port: portOf(a.Config().BaseURL), Local: local}
	if v.Local {
		v.Svc = ws.serviceView(r, id, v.Port, *engine.KindOf(a.Config().Type).Service)
		v.Svc.Up = v.Answering()
		if sup := v.Svc.Active; sup != nil {
			v.StopCost, v.RestartCost = stopCost(o, sup, "stop"), stopCost(o, sup, "restart")
		}
	}
	if v.Starting() != "" {
		for i := range v.List {
			if v.List[i].ID == id {
				v.List[i].State = "starting"
			}
		}
	}
	ws.renderFragment(w, "engine-head", &v)
}

// listStates is every engine's state for the engine list: the probe cache's,
// except for the engine the header just read.
func (ws *Server) listStates(o omlx.Overview) []engine.NavEngine {
	list := ws.engines.NavEngines()
	for i := range list {
		if list[i].ID != o.EngineID {
			continue
		}
		switch o.State {
		case omlx.StateDown:
			list[i].State = "offline"
		case omlx.StateAuth:
			list[i].State = "auth"
		default:
			list[i].State = "online"
		}
	}
	return list
}
