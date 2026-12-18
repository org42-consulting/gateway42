package web

import (
	"context"
	"errors"
	"fmt"
	"gateway42/internal/engine"
	"gateway42/internal/host"
	"gateway42/internal/httpx"
	"gateway42/internal/mflux"
	"gateway42/internal/omlx"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
)

// mfluxible's Models tab: the image models it supports, which of them are
// saved on this Mac, and a switch between those. A switch changes the model
// line of config.toml (after a backup) and restarts the launchd agent; a job
// watches the restart and puts the old file back when the new model does not
// start. Downloading a model is Org42's job: a model that is not saved here is
// never offered, so a switch never starts a download.

// ImageModelsView is an image engine's Models tab.
type ImageModelsView struct {
	EngineID int
	Running  string // the key mfluxible runs; "" = not known
	Rows     []ImageModelRow
	Blocked  string // why no switch is offered; "" = it is
	Err      string // why the list is not known
}

// ImageModelRow is one model mfluxible supports.
type ImageModelRow struct {
	Key     string
	Running bool
	OnDisk  bool
	Size    int64
	Confirm []string // what switching to it means, shown before it runs
	Anyway  bool     // it may not fit in memory: the button says "Switch anyway"
}

// switchTarget is what a switch, or the tab, needs to know about this Mac's
// mfluxible: its agent, its setup and what it runs now.
type switchTarget struct {
	svc   host.Service
	sup   *host.Supervisor
	setup mflux.Setup
	o     omlx.Overview
	model string // what it runs
}

// readSwitchTarget probes the agent, reads its environment and config.toml,
// and asks mfluxible what it runs. A non-empty why says why no switch is
// possible, in the page's words.
func (ws *Server) readSwitchTarget(ctx context.Context, id int, a *engine.OpenAICompatAdapter, fresh bool) (t switchTarget, why string, code int) {
	spec := *engine.KindOf(a.Config().Type).Service
	t.svc = host.Probe(ctx, ws.runner, spec, portOf(a.Config().BaseURL))
	if t.svc.Unread {
		return t, "launchctl did not answer, so gateway42 cannot tell how mfluxible is run on this Mac. Try again.", http.StatusServiceUnavailable
	}
	if t.sup = t.svc.Active(); t.sup == nil || t.sup.Kind != "launchd" {
		return t, "No launchd agent runs mfluxible on this Mac, so gateway42 cannot switch its model.", http.StatusConflict
	}
	env, err := mflux.AgentEnv(ctx, ws.runner, t.sup.PlistFile)
	if err != nil {
		slog.Warn("image models: agent environment", "engine", id, "err", err)
		return t, "gateway42 could not read the launchd agent's settings, so it cannot tell what decides the model.", http.StatusServiceUnavailable
	}
	if t.setup, err = mflux.ReadSetup(ws.home, env); err != nil {
		slog.Warn("image models: config.toml", "engine", id, "err", err)
		return t, "gateway42 could not read mfluxible's config.toml.", http.StatusInternalServerError
	}
	if fresh {
		ws.omlx.Invalidate(id)
	}
	t.o, _ = ws.overviewFor(ctx, id)
	if t.o.State != omlx.StateRunning || t.o.Image == nil || t.o.Image.Model == nil || t.o.Image.Model.Name == "" {
		return t, "mfluxible does not answer, so gateway42 cannot tell which model it runs.", http.StatusConflict
	}
	t.model = t.o.Image.Model.Name
	if t.setup.Blocked != "" {
		return t, t.setup.Blocked, http.StatusConflict
	}
	return t, "", 0
}

// imageModelsView builds engine id's Models tab.
func (ws *Server) imageModelsView(ctx context.Context, id int, a *engine.OpenAICompatAdapter) *ImageModelsView {
	v := &ImageModelsView{EngineID: id}
	t, why, _ := ws.readSwitchTarget(ctx, id, a, false)
	v.Running = t.model
	if t.model == "" {
		v.Err = why
		return v
	}
	if why != "" {
		v.Blocked = why
		v.Rows = []ImageModelRow{{Key: t.model, Running: true}}
		return v
	}
	free, known := ws.freeAfter(t.o)
	for _, key := range t.o.Image.Available {
		row := ImageModelRow{Key: key, Running: key == t.model}
		if !row.Running {
			row.Size, row.OnDisk = t.setup.OnDisk(key)
			if row.OnDisk {
				row.Confirm, row.Anyway = switchConfirm(t.model, t.o.Image.Model.Title(), key, row.Size, free, known)
			}
		}
		v.Rows = append(v.Rows, row)
	}
	return v
}

// freeAfter is how much of this Mac's memory is free once image engine o's
// model leaves it: what the monitor last read as free, plus what MLX holds
// for o (nothing when o does not say). known is false without a fresh
// reading of this Mac.
func (ws *Server) freeAfter(o omlx.Overview) (int64, bool) {
	h := ws.freshHost(time.Now())
	if h.MemTotal <= 0 || h.MemUsed < 0 {
		return 0, false
	}
	free := h.MemTotal - h.MemUsed
	if o.MemUsed > 0 {
		free += o.MemUsed
	}
	return free, true
}

// switchConfirm is what a switch from running (titled title) to key takes
// away and whether key fits: need is key's saved size, the memory its weights
// take; free what is free once running leaves memory. anyway is true when it
// may not fit.
func switchConfirm(running, title, key string, need, free int64, known bool) (lines []string, anyway bool) {
	lines = []string{
		"Images are unavailable for a few minutes while mfluxible restarts with " + key + ".",
		"Its name in the model list changes from " + running + " to " + key +
			`. Apps that ask for the old name get "model not found" until they use the new one.`,
	}
	if title == "" {
		title = running
	}
	gb := func(n int64) string { return fmt.Sprintf("%.0f GB", float64(n)/1e9) }
	switch {
	case !known || need <= 0:
		lines = append(lines, "Whether it fits is not known.")
	case free >= need:
		lines = append(lines, fmt.Sprintf("It needs about %s; about %s is free once %s leaves memory.", engine.FormatBytes(need), gb(free), title))
	default:
		lines = append(lines, fmt.Sprintf("It needs about %s, but only about %s is free once %s leaves memory. "+
			"Other models or macOS may have to give up memory, and images may fail.", engine.FormatBytes(need), gb(free), title))
		anyway = true
	}
	return lines, anyway
}

// handleImageModelSwitch switches engine {id} to the image model in the
// form's model: a local mfluxible run by a launchd agent, the model one it
// supports, saved on this Mac and not running.
func (ws *Server) handleImageModelSwitch(w http.ResponseWriter, r *http.Request) {
	id, a, spec, ok := ws.serviceTarget(w, r)
	if !ok {
		return
	}
	if engine.KindOf(a.Config().Type).Reader != engine.ReaderImage {
		httpx.JSON(w, http.StatusNotFound, actionResult{Message: "This engine has no image models"})
		return
	}
	key := strings.TrimSpace(r.FormValue("model"))

	ws.svc.mu.Lock()
	if j := ws.svc.jobs[id]; j != nil && j.State == "running" {
		ws.svc.mu.Unlock()
		httpx.JSON(w, http.StatusConflict, actionResult{Message: j.busy(spec)})
		return
	}
	if ws.svc.busy {
		ws.svc.mu.Unlock()
		httpx.JSON(w, http.StatusConflict, actionResult{Message: "Another service action is still running"})
		return
	}
	ws.svc.busy = true
	ws.svc.mu.Unlock()
	defer func() {
		ws.svc.mu.Lock()
		ws.svc.busy = false
		ws.svc.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	t, why, code := ws.readSwitchTarget(ctx, id, a, true)
	if why != "" {
		httpx.JSON(w, code, actionResult{Message: why})
		return
	}
	switch _, onDisk := t.setup.OnDisk(key); {
	case !slices.Contains(t.o.Image.Available, key):
		httpx.JSON(w, http.StatusConflict, actionResult{Message: fmt.Sprintf("mfluxible does not offer %q.", key)})
		return
	case key == t.model:
		httpx.JSON(w, http.StatusConflict, actionResult{Message: key + " is already running."})
		return
	case !onDisk:
		httpx.JSON(w, http.StatusConflict, actionResult{Message: key + " is not on this Mac. Downloading image models is Org42's job."})
		return
	}

	backup, err := mflux.SwitchModel(t.setup.ConfigPath, key, time.Now())
	if err != nil {
		slog.Error("image model switch: config.toml", "engine", id, "path", t.setup.ConfigPath, "err", err)
		msg := "gateway42 could not change config.toml, so nothing was changed."
		if errors.Is(err, mflux.ErrBackup) {
			msg = "gateway42 could not back up config.toml, so nothing was changed."
		}
		httpx.JSON(w, http.StatusInternalServerError, actionResult{Message: msg})
		return
	}
	sup := *t.sup
	if err := host.RunCommands(ctx, ws.runner, host.Commands(&sup, "restart", t.svc.BrewPath, host.GUIDomain())); err != nil {
		rerr := mflux.Restore(t.setup.ConfigPath, backup)
		slog.Error("image model switch: restart", "engine", id, "err", err, "restored", rerr == nil)
		httpx.JSON(w, http.StatusBadGateway, actionResult{Message: "launchctl could not restart mfluxible (" + err.Error() +
			"), so gateway42 put config.toml back."})
		return
	}
	slog.Info("image model switch", "engine", id, "from", t.model, "to", key, "backup", backup)
	job := &serviceJob{Verb: "switch", Model: key, Previous: t.model, Since: time.Now(), State: "running"}
	pid := sup.PID
	ws.addJob(id, job, ws.switchWait)
	go ws.switchJob(id, a, spec, ws.afterCommand(sup), pid, job, t.setup.ConfigPath, backup)
	httpx.JSON(w, http.StatusOK, actionResult{OK: true, Message: "mfluxible is restarting with " + key + ". This page says when it is ready."})
}

// switchJob watches a model switch until /health reports the new model
// loaded (done), or the process exits, a new process runs another model, or
// switchWait passes: then it puts the old config.toml back and restarts the
// agent. pidBefore is the process from before the restart, whose answers do
// not count.
func (ws *Server) switchJob(id int, a *engine.OpenAICompatAdapter, spec host.ServiceSpec, sup host.Supervisor, pidBefore int,
	job *serviceJob, path, backup string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*ws.switchWait+2*time.Minute)
	defer cancel()
	why := ws.waitModel(ctx, id, a, sup.Label, sup.Runs, pidBefore, job.Model, job.Since.Add(ws.switchWait))
	if why == "" {
		ws.endJob(id, spec, job, "done", "mfluxible runs "+job.Model+" now.")
		return
	}

	slog.Warn("image model switch failed", "engine", id, "model", job.Model, "why", why)
	if err := mflux.Restore(path, backup); err != nil {
		slog.Error("image model switch: restore", "engine", id, "backup", backup, "err", err)
		ws.endJob(id, spec, job, "failed", job.Model+" did not start, and gateway42 could not put "+job.Previous+" back. The old config.toml is "+backup+".")
		return
	}
	// Putting the old model back is part of the switch: the job runs on,
	// and the dashboard reads "starting", until the old model answers.
	pid := ws.afterCommand(sup).PID // the process that failed
	rctx, rcancel := context.WithTimeout(context.Background(), 30*time.Second)
	err := host.RunCommands(rctx, ws.runner, host.Commands(&sup, "restart", "", host.GUIDomain()))
	rcancel()
	if err != nil {
		slog.Error("image model switch: restart after restore", "engine", id, "err", err)
		ws.endJob(id, spec, job, "failed", job.Model+" did not start. gateway42 put "+job.Previous+" back, but could not restart mfluxible: "+err.Error())
		return
	}
	ws.svc.mu.Lock()
	job.Back = true
	ws.svc.mu.Unlock()
	if ws.monitor != nil {
		ws.monitor.RecordStarting(id, job.Since, time.Now().Add(ws.switchWait))
	}
	msg := job.Model + " did not start, so gateway42 put " + job.Previous + " back and restarted mfluxible."
	after := ws.afterCommand(sup)
	if why := ws.waitModel(ctx, id, a, sup.Label, after.Runs, pid, job.Previous, time.Now().Add(ws.switchWait)); why != "" {
		slog.Warn("image model switch: the old model did not come back", "engine", id, "model", job.Previous, "why", why)
		msg = job.Model + " did not start. gateway42 put " + job.Previous + " back, but mfluxible did not start with it either. Its log on the Host & logs tab says why."
	}
	ws.endJob(id, spec, job, "failed", msg)
}

// waitModel watches launchd agent label until engine id reports model
// loaded, and says why not ("" when it did): its process exited (launchd's
// runs rose past runs), a new process (not pidBefore) runs another model, or
// deadline passed.
func (ws *Server) waitModel(ctx context.Context, id int, a *engine.OpenAICompatAdapter, label string, runs, pidBefore int,
	model string, deadline time.Time) string {
	for {
		now, read := host.ReadAgent(ctx, ws.runner, label)
		if read && exited(now, &runs) {
			return "its process exited"
		}
		o := omlx.ImageSnapshot(ctx, id, a.Config().Name, a)
		if o.State == omlx.StateRunning && o.Image != nil && o.Image.Model != nil {
			switch name := o.Image.Model.Name; {
			case name == model && o.Image.ModelLoaded:
				return ""
			case name != model && read && now.PID > 0 && now.PID != pidBefore:
				return "it started with " + name
			}
		}
		if !time.Now().Before(deadline) {
			return "it did not answer in time"
		}
		select {
		case <-ctx.Done():
			return "it did not answer in time"
		case <-time.After(ws.svcTick):
		}
	}
}
