package web

import (
	"context"
	"gateway42/internal/engine"
	"net/http"
	"time"
)

// The Manage engines tab: every configured engine (oMLX or not) with its
// status, and the form that adds or edits one. It moved here from Settings;
// the form still posts to /admin/engine-settings and /admin/engine-remove,
// which come back here (enginesManagePage).

// ManageView is the engine list of the Manage engines tab.
type ManageView struct {
	Engines []engine.Config
	Up      map[int]bool
	Models  map[int][]engine.ModelDetail // non-oMLX engines; oMLX links to its Models tab
}

func (ws *Server) handleEnginesManage(w http.ResponseWriter, r *http.Request) {
	data, ok := ws.enginesPageData(w, r, "manage")
	if !ok {
		return
	}
	if data.Manage == nil {
		data.Manage = ws.manageView(r.Context())
	}
	ws.renderPage(w, "engines", data)
}

// manageView reads every engine's status from the probe cache: render the
// cached state and refresh behind the response, blocking (briefly) only on a
// cold cache, as the dashboard does. oMLX engines are asked nothing more.
func (ws *Server) manageView(ctx context.Context) *ManageView {
	snap, stale := ws.engines.ProbeSnapshot()
	if len(snap) == 0 {
		warm, cancel := context.WithTimeout(ctx, 3*time.Second)
		ws.engines.WarmProbes(warm)
		cancel()
		snap, stale = ws.engines.ProbeSnapshot()
	}
	if stale {
		go ws.engines.WarmProbes(context.Background())
	}
	v := &ManageView{Engines: ws.engines.Configs(), Up: map[int]bool{}, Models: map[int][]engine.ModelDetail{}}
	for _, e := range v.Engines {
		v.Up[e.ID] = snap[e.ID].Status
		if e.Type != engine.TypeOMLX {
			v.Models[e.ID] = snap[e.ID].Details
		}
	}
	return v
}
