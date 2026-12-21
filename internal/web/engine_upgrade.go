package web

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"gateway42/internal/engine"
	"gateway42/internal/host"
	"gateway42/internal/httpx"
)

// The Update button: build the new version through Homebrew in the
// background, while the old one serves, then restart the engine and see that
// it answers. A helper such as Splash is updated the same way but needs no
// restart: the engine starts the new version with the next model it loads.

// offeredVersion is the version the card may offer: the last check found it,
// and what is installed has not changed since. "" = none.
func offeredVersion(u engineUpdate, p host.BrewPackage) string {
	if u.Available == p.Installed || u.Installed != p.Installed {
		return ""
	}
	return u.Available
}

// beginUpdate makes job engine id's, or says what is in the way. It does not
// go through addJob: the engine serves during the build, so the monitor must
// not take an outage then for a start.
func (ws *Server) beginUpdate(id int, spec host.ServiceSpec, job *serviceJob) (refusal string) {
	ws.svc.mu.Lock()
	defer ws.svc.mu.Unlock()
	if j := ws.svc.jobs[id]; j != nil && j.State == "running" {
		return j.busy(spec)
	}
	if ws.svc.busy {
		return "Another service action is still running"
	}
	if ws.svc.checking != 0 {
		return "An update check is still running"
	}
	for _, j := range ws.svc.jobs {
		if j.State == "running" && j.Verb == verbUpdate {
			return "Another engine is still updating"
		}
	}
	ws.svc.jobs[id] = job
	return ""
}

func (ws *Server) handleUpdateInstall(w http.ResponseWriter, r *http.Request) {
	id, a, spec, ok := ws.serviceTarget(w, r)
	if !ok {
		return
	}
	// "package" names the helper to update; without it, the engine itself.
	pkg, helper := spec, r.FormValue("package")
	if helper != "" {
		i := slices.IndexFunc(spec.Helpers, func(h host.ServiceSpec) bool { return h.BrewFormula == helper })
		if i < 0 {
			httpx.JSON(w, http.StatusBadRequest, actionResult{Message: "gateway42 does not update that package"})
			return
		}
		pkg = spec.Helpers[i]
	}
	u, err := ws.loadUpdateOf(id, helper)
	if err != nil {
		slog.Error("engine updates: read", "engine", id, "helper", helper, "err", err)
		httpx.JSON(w, http.StatusInternalServerError, actionResult{Message: "Could not read what the last check found"})
		return
	}
	job := &serviceJob{Verb: verbUpdate, Version: u.Available, Since: time.Now(), State: "running"}
	if helper != "" {
		job.Helper = pkg.Name
	}
	refusal := ws.beginUpdate(id, spec, job)
	if refusal != "" {
		httpx.JSON(w, http.StatusConflict, actionResult{Message: refusal})
		return
	}
	// With the slot taken, look again: the card may be old.
	p, err := host.BrewInfo(r.Context(), ws.runner, pkg)
	switch {
	case err != nil:
		refusal = "Couldn't ask Homebrew about " + pkg.Name + ". Try again."
	case offeredVersion(u, p) == "":
		refusal = "There is no update to install. Check again first."
	default:
		refusal = blockedReason(p)
	}
	if refusal != "" {
		ws.svc.mu.Lock()
		delete(ws.svc.jobs, id)
		ws.svc.mu.Unlock()
		httpx.JSON(w, http.StatusConflict, actionResult{Message: refusal})
		return
	}
	slog.Info("engine admin action", "engine", id, "kind", spec.Name, "action", verbUpdate, "package", pkg.BrewFormula, "from", p.Installed, "to", u.Available)
	go ws.upgradeJob(id, spec, helper, job, func() (bool, string) {
		if helper != "" {
			return ws.upgradeHelper(id, pkg, p.Installed)
		}
		return ws.upgrade(id, a, spec, p.Installed)
	})
	httpx.JSON(w, http.StatusAccepted, actionResult{OK: true})
}

// upgradeJob runs one update to its end and keeps how it went for the card.
func (ws *Server) upgradeJob(id int, spec host.ServiceSpec, helper string, job *serviceJob, run func() (ok bool, msg string)) {
	ok, msg := run()
	ws.saveUpdate(id, helper, func(u *engineUpdate) { u.Result, u.ResultOK = msg, ok })
	state, note := "done", msg
	if !ok {
		// Homebrew's output is long, and the header is one line.
		state, note = "failed", "The last update had a problem. Settings, Maintenance says what."
	}
	ws.endJob(id, spec, job, state, note)
}

// install has Homebrew install pkg's newest version and stores what is there
// then. What is installed decides, not the exit code: Homebrew also fails when
// the new version is in place but a later step went wrong; problem is what it
// said then. When version is "", nothing new was installed and problem is why.
func (ws *Server) install(ctx context.Context, id int, helper string, pkg host.ServiceSpec, from, idle string) (version, problem string) {
	buildErr := host.BrewUpgrade(ctx, ws.runner, pkg)
	p, err := host.BrewInfo(ctx, ws.runner, pkg)
	switch {
	case buildErr != nil && (err != nil || p.Installed == from):
		return "", "The update failed" + idle + ". Homebrew said: " + buildErr.Error()
	case err != nil:
		return "", "Homebrew finished, but did not say which version is installed now" + idle + "."
	case p.Installed == from:
		return "", "Homebrew finished, but " + pkg.Name + " is still " + from + "."
	}
	ws.saveUpdate(id, helper, func(u *engineUpdate) { u.Installed, u.Available, u.Err = p.Installed, "", "" })
	if buildErr != nil {
		return p.Installed, buildErr.Error()
	}
	return p.Installed, ""
}

// upgradeHelper updates a program the engine starts by itself. Nothing is
// restarted: models it already serves stay on the old version, whose files
// BrewUpgrade leaves in place.
func (ws *Server) upgradeHelper(id int, pkg host.ServiceSpec, from string) (ok bool, msg string) {
	version, problem := ws.install(context.Background(), id, pkg.BrewFormula, pkg, from, "")
	switch {
	case version == "":
		return false, problem
	case problem != "":
		return false, version + " is installed, but Homebrew reported a problem. Homebrew said: " + problem
	}
	return true, "Updated to " + version + ". Models that " + pkg.Name + " already serves use it from their next load."
}

// upgrade builds the new version and restarts the engine if a service ran it.
// It outlives its request; each command has its own time limit.
func (ws *Server) upgrade(id int, a *engine.OpenAICompatAdapter, spec host.ServiceSpec, from string) (ok bool, msg string) {
	ctx := context.Background()
	svc := host.Probe(ctx, ws.runner, spec, portOf(a.Config().BaseURL))
	if svc.Unread {
		return false, "Nothing was updated: brew or launchctl did not answer, so gateway42 cannot tell how " + spec.Name + " is run on this Mac. Try again."
	}
	version, problem := ws.install(ctx, id, "", spec, from, "; "+spec.Name+" was not restarted")
	switch {
	case version == "":
		return false, problem
	case problem != "":
		return false, version + " is installed, but Homebrew reported a problem. " + spec.Name + " was not restarted and will use " +
			version + " at its next start. Homebrew said: " + problem
	}

	done := "Updated to " + version
	sup := svc.Active()
	switch {
	case svc.ForeignPort():
		return true, done + ". No service runs " + spec.Name + ", so restart it yourself to use it."
	case sup == nil || !sup.Loaded:
		return true, done + ". " + spec.Name + " was stopped and stays stopped."
	}
	starting := func() {
		if ws.monitor != nil {
			now := time.Now()
			ws.monitor.RecordStarting(id, now, now.Add(ws.svcWait+90*time.Second))
		}
	}
	starting()
	if err := host.RunCommands(ctx, ws.runner, host.Commands(sup, "restart", svc.BrewPath, host.GUIDomain())); err != nil {
		return false, done + ", but the restart failed: " + err.Error()
	}
	// Again: the monitor forgets a start once the engine answers, and the old
	// process may have answered while the command ran.
	starting()
	if waitHealth(ctx, a, true, ws.svcWait, ws.svcTick) != nil {
		return false, done + ", but " + spec.Name + " did not answer after the restart. Its log says why."
	}
	return true, done + ". " + spec.Name + " is answering."
}
