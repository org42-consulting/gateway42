package web

import (
	"fmt"
	"gateway42/internal/engine"
	"gateway42/internal/host"
	"gateway42/internal/omlx"
	"time"
)

// costFresh is how old an overview may be and still say what oMLX is doing
// now. The page asks every 10 s; a slow oMLX is answered from the cache.
const costFresh = 30 * time.Second

// stopCost is what stopping (or restarting) the engine takes away, a line
// each: the requests, the models, and how it comes back.
func stopCost(o omlx.Overview, sup *host.Supervisor, verb string) []string {
	if o.Kind == omlx.KindImage {
		return imageStopCost(o, sup, verb)
	}
	var lines []string
	switch {
	case o.State == omlx.StateAuth:
		lines = []string{"oMLX rejects gateway42's API key, so what it is doing now is not known."}
	case o.State != omlx.StateRunning || time.Since(o.FetchedAt) > costFresh:
		lines = []string{"oMLX does not answer, so what it is doing now is not known."}
	default:
		lines = []string{requestCost(o), modelCost(o)}
	}
	if verb == "restart" {
		return append(lines, "It starts again by itself.")
	}
	return append(lines, staysDown(sup))
}

// staysDown is how a stopped engine stays down under sup.
func staysDown(sup *host.Supervisor) string {
	if sup.Kind == "brew" {
		return "It stays down, also after the Mac restarts, until someone starts it here."
	}
	return "It stays down until someone starts it here. After a restart of the Mac, launchd may start it again."
}

// imageStopCost is stopCost for mfluxible: one render at a time and one model,
// whose memory /health reports.
func imageStopCost(o omlx.Overview, sup *host.Supervisor, verb string) []string {
	var lines []string
	if o.State != omlx.StateRunning || time.Since(o.FetchedAt) > costFresh {
		lines = []string{"mfluxible does not answer, so what it is doing now is not known."}
	} else {
		fail := "Image requests fail until mfluxible is started again."
		if verb == "restart" {
			fail = "Image requests fail while mfluxible restarts."
		}
		lines = []string{fail + " A render that is running now fails."}
		if im := o.Image; im != nil && im.ModelLoaded && im.Model != nil && o.MemUsed > 0 {
			lines = append(lines, im.Model.Title()+" leaves memory ("+engine.FormatBytes(o.MemUsed)+").")
		}
	}
	if verb == "restart" {
		return append(lines, "It starts again by itself. Images work again once the model has loaded.")
	}
	return append(lines, staysDown(sup))
}

func requestCost(o omlx.Overview) string {
	if !o.RatesKnown { // /api/status was not read
		return "Whether a request is running is not known."
	}
	count := func(n int, doing string) string {
		if n == 1 {
			return "1 request is " + doing
		}
		return fmt.Sprintf("%d requests are %s", n, doing)
	}
	fail := "They fail."
	if o.Active+o.Waiting == 1 {
		fail = "It fails."
	}
	switch {
	case o.Active == 0 && o.Waiting == 0:
		return "No request is running."
	case o.Waiting == 0:
		return count(o.Active, "running") + ". " + fail
	case o.Active == 0:
		return count(o.Waiting, "waiting") + ". " + fail
	}
	is := "are"
	if o.Waiting == 1 {
		is = "is"
	}
	return fmt.Sprintf("%s and %d %s waiting. %s", count(o.Active, "running"), o.Waiting, is, fail)
}

func modelCost(o omlx.Overview) string {
	if o.Errors["models"] != "" {
		return "Which models are in memory is not known."
	}
	n := len(o.Models)
	if n == 0 {
		return "No model is in memory."
	}
	names := make([]string, n)
	var total int64
	sized := true // a load time over part of the models would be too short
	for i, m := range o.Models {
		names[i] = m.ID
		if m.ResidentBytes > 0 {
			names[i] += " (" + engine.FormatBytes(m.ResidentBytes) + ")"
		}
		total += m.ResidentBytes
		sized = sized && m.ResidentBytes > 0
	}
	if n > 4 {
		names = append(names[:3], fmt.Sprintf("%d more", n-3))
	}
	s, again := fmt.Sprintf("%d models leave memory: %s.", n, listed(names)), "them"
	if n == 1 {
		s, again = fmt.Sprintf("1 model leaves memory: %s.", names[0]), "it"
	}
	if sec := omlx.ReloadSeconds(total, o.LoadSecPerGiB); sized && sec > 0 {
		s += fmt.Sprintf(" Loading %s again takes about %s.", again, roughTime(sec))
	}
	return s
}
