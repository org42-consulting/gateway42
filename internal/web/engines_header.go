package web

import (
	"gateway42/internal/engine"
	"gateway42/internal/host"
	"gateway42/internal/httpx"
	"gateway42/internal/omlx"
	"net/http"
	"strconv"
	"time"

	"github.com/gorilla/mux"
)

// The engine header: status, version, uptime and the service controls, above
// every tab. It loads after the page, so a slow launchctl probe never holds
// the page up. It also carries every engine's state and status line for the
// engine list, so the list stays current and never disagrees with the header.

// HeaderView is the engine header fragment.
type HeaderView struct {
	O     omlx.Overview
	List  []ChipState // every engine, for the engine list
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
	v := HeaderView{O: o, List: ws.chipStates(o, time.Now()), Port: portOf(a.Config().BaseURL), Local: local}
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
				v.List[i].State, v.List[i].Brief = "starting", v.Starting()+"…"
			}
		}
	}
	ws.renderFragment(w, "engine-head", &v)
}

// ChipState is one engine as the engine list shows it: the state that colours
// its dot (running, down, auth, starting, stopped or unknown) and its status
// line.
type ChipState struct {
	ID           int
	State, Brief string
}

// engineCards is the Dashboard's card for every engine the monitor's latest
// check read, by engine ID: empty without a monitor or before its first check.
func (ws *Server) engineCards(now time.Time) map[int]EngineCard {
	cards := map[int]EngineCard{}
	if ws.monitor == nil {
		return cards
	}
	for _, e := range ws.monitor.Latest().Engines {
		cards[e.Config.ID] = engineCard(e, now, time.Local)
	}
	return cards
}

// chipFor is engine id's chip from cards; an engine the monitor has not read
// yet is still being checked.
func chipFor(cards map[int]EngineCard, id int) ChipState {
	c, ok := cards[id]
	if !ok {
		return ChipState{ID: id, State: "unknown", Brief: "Checking…"}
	}
	return ChipState{ID: id, State: c.State, Brief: c.Brief()}
}

// agreeWith corrects the chip of the engine the header just read, so the two
// never contradict each other: when the live reading and the chip disagree on
// whether the engine answers, the chip takes the header's word. Down, stopped
// and starting say more than "Not answering", so they stand while it is down.
func (c ChipState) agreeWith(live omlx.State) ChipState {
	switch live {
	case omlx.StateRunning:
		if c.State != "running" {
			c.State, c.Brief = "running", "Running"
		}
	case omlx.StateAuth:
		if c.State != "auth" {
			c.State, c.Brief = "auth", "Key rejected"
		}
	default:
		switch c.State {
		case "running", "auth", "unknown":
			c.State, c.Brief = "down", "Not answering"
		}
	}
	return c
}

// chipStates is every engine's chip, in the engine list's order, from the
// monitor's latest check; the engine the header just read agrees with o.
func (ws *Server) chipStates(o omlx.Overview, now time.Time) []ChipState {
	cards := ws.engineCards(now)
	var list []ChipState
	for _, e := range ws.engines.Configs() {
		c := chipFor(cards, e.ID)
		if e.ID == o.EngineID {
			c = c.agreeWith(o.State)
		}
		list = append(list, c)
	}
	return list
}
