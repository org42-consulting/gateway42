package web

import (
	"net/http"
	"strconv"
)

// Adding, editing and removing engines. Add has a page of its own, beside the
// engine list; an engine's connection and its removal are cards on its
// Settings tab. The forms post to /admin/engine-settings and
// /admin/engine-remove and come back to the addresses below.

const (
	enginesPage   = "/admin/engines"
	engineAddPage = "/admin/engines/add"
)

func engineOverviewPage(id int) string { return enginesPage + "?engine=" + strconv.Itoa(id) }
func engineSettingsPage(id int) string {
	return enginesPage + "/config?engine=" + strconv.Itoa(id)
}

func (ws *Server) handleEngineAdd(w http.ResponseWriter, r *http.Request) {
	data, ok := ws.enginesPageData(w, r, "add")
	if !ok {
		return
	}
	ws.renderPage(w, "engines", data)
}

// handleEnginesManage keeps the old address of the engine list working.
func (ws *Server) handleEnginesManage(w http.ResponseWriter, r *http.Request) {
	to := enginesPage
	if id, err := strconv.Atoi(r.URL.Query().Get("engine")); err == nil {
		to = engineOverviewPage(id)
	}
	http.Redirect(w, r, to, http.StatusFound)
}
