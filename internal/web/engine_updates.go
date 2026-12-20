package web

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"gateway42/internal/engine"
	"gateway42/internal/host"
	"gateway42/internal/httpx"

	"github.com/gorilla/mux"
)

// Engine updates: whether Homebrew has a newer version of an engine it
// installed on this Mac. Looked up once a day unless the admin turns it off,
// and shown in the Settings tab's Maintenance card. A box without internet
// fails one quiet attempt a day; nothing else waits for it.

const (
	updateEvery     = 24 * time.Hour   // between two attempts, good or not
	updateLookEvery = time.Hour        // how often the background task looks for one that is due
	updateLookFirst = time.Minute      // after gateway42 starts
	updateCheckWait = 10 * time.Minute // one whole check
)

// engineUpdate is what gateway42 remembers of an engine's updates, as JSON in
// the settings table. The zero value is an engine never checked, checks on.
type engineUpdate struct {
	Off       bool      `json:"off,omitempty"`
	TriedAt   time.Time `json:"tried_at"`   // the last attempt, good or not
	CheckedAt time.Time `json:"checked_at"` // the last good check
	Installed string    `json:"installed,omitempty"`
	Available string    `json:"available,omitempty"` // "" = up to date at CheckedAt
	Err       string    `json:"err,omitempty"`       // why the last attempt failed
	// Result is how the last update ended, shown until the next good check.
	Result   string `json:"result,omitempty"`
	ResultOK bool   `json:"result_ok,omitempty"`
}

func updateKey(id int) string { return "engine_update:" + strconv.Itoa(id) }

// checkDue reports whether the daily check should run. A last attempt in the
// future means that the clock was set back: that is due too.
func checkDue(u engineUpdate, now time.Time) bool {
	since := now.Sub(u.TriedAt)
	return !u.Off && (since >= updateEvery || since < 0)
}

func (ws *Server) loadUpdate(id int) (engineUpdate, error) {
	var u engineUpdate
	raw, ok, err := ws.store.Setting(updateKey(id))
	if err != nil || !ok || raw == "" {
		return u, err
	}
	err = json.Unmarshal([]byte(raw), &u)
	return u, err
}

// editUpdate changes what is stored for engine id.
func (ws *Server) editUpdate(id int, fn func(*engineUpdate)) error {
	ws.updMu.Lock()
	defer ws.updMu.Unlock()
	u, err := ws.loadUpdate(id)
	if err != nil {
		return err
	}
	fn(&u)
	raw, err := json.Marshal(u)
	if err != nil {
		return err
	}
	return ws.store.SetSetting(updateKey(id), string(raw))
}

// forgetUpdate drops what is stored for a removed engine: its id may be used
// again.
func (ws *Server) forgetUpdate(id int) {
	ws.updMu.Lock()
	defer ws.updMu.Unlock()
	if err := ws.store.SetSetting(updateKey(id), ""); err != nil {
		slog.Error("engine updates: forget", "engine", id, "err", err)
	}
}

// saveUpdate is editUpdate for background work: it leaves an engine alone
// that was removed meanwhile, and logs a failure.
func (ws *Server) saveUpdate(id int, fn func(*engineUpdate)) {
	if ws.engineAdapter(id) == nil {
		return
	}
	if err := ws.editUpdate(id, fn); err != nil {
		slog.Error("engine updates: save", "engine", id, "err", err)
	}
}

// beginCheck takes this Mac's one check slot: `brew update` is machine-wide,
// and must not change the lists under an upgrade.
func (ws *Server) beginCheck(id int) bool {
	ws.svc.mu.Lock()
	defer ws.svc.mu.Unlock()
	if ws.svc.checking != 0 {
		return false
	}
	for _, j := range ws.svc.jobs {
		if j.State == "running" && j.Verb == verbUpdate {
			return false
		}
	}
	ws.svc.checking = id
	return true
}

func (ws *Server) endCheck() {
	ws.svc.mu.Lock()
	ws.svc.checking = 0
	ws.svc.mu.Unlock()
}

// startCheck checks engine id in the background; false when a check or an
// update already runs.
func (ws *Server) startCheck(id int, spec host.ServiceSpec) bool {
	if !ws.beginCheck(id) {
		return false
	}
	go func() {
		defer ws.endCheck()
		ctx, cancel := context.WithTimeout(context.Background(), updateCheckWait)
		defer cancel()
		ws.runCheck(ctx, id, spec, time.Now())
	}()
	return true
}

// runCheck asks Homebrew and stores the answer as of now. An engine Homebrew
// did not install has nothing to store, nor has a check cut off by a shutdown.
func (ws *Server) runCheck(ctx context.Context, id int, spec host.ServiceSpec, now time.Time) {
	p, err := host.CheckBrewUpdate(ctx, ws.runner, spec)
	if errors.Is(err, host.ErrNotBrew) || errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	slog.Info("engine update check", "engine", id, "kind", spec.Name, "installed", p.Installed, "available", p.Available, "err", err)
	ws.saveUpdate(id, func(u *engineUpdate) {
		u.TriedAt = now
		if err != nil {
			u.Err = shortReason(err)
			return
		}
		u.CheckedAt, u.Installed, u.Available, u.Err = now, p.Installed, p.Available, ""
		u.Result, u.ResultOK = "", false
	})
}

// shortReason is the end of what Homebrew said, on one line.
func shortReason(err error) string {
	lines := strings.Split(strings.TrimSpace(err.Error()), "\n")
	return strings.TrimRight(strings.Join(lines[max(0, len(lines)-3):], " "), ". ")
}

// RunUpdateChecks looks for engines whose daily check is due, until ctx ends.
func (ws *Server) RunUpdateChecks(ctx context.Context) {
	timer := time.NewTimer(updateLookFirst)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		ws.lookForUpdates(ctx, time.Now())
		timer.Reset(updateLookEvery)
	}
}

// lookForUpdates checks every engine that is due, one after another. One
// whose state cannot be read is left alone: its checks may be turned off.
func (ws *Server) lookForUpdates(ctx context.Context, now time.Time) {
	for _, c := range ws.engines.Configs() {
		spec := engine.KindOf(c.Type).Service
		if spec == nil || spec.BrewFormula == "" || !host.IsLocalURL(c.BaseURL) {
			continue
		}
		u, err := ws.loadUpdate(c.ID)
		if err != nil {
			slog.Error("engine updates: read", "engine", c.ID, "err", err)
			continue
		}
		if !checkDue(u, now) || !ws.beginCheck(c.ID) {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, updateCheckWait)
		ws.runCheck(cctx, c.ID, *spec, now)
		cancel()
		ws.endCheck()
	}
}

// UpdatesView is the Maintenance card's updates block.
type UpdatesView struct {
	EngineID int
	Name     string
	Line     string // the state in one line
	Failed   string // the last attempt failed: when and why
	Blocked  string // why the available version cannot be installed
	Offered  string // the version the card offers; "" = none
	Controls bool   // the switch and Check now
	Daily    bool
	Busy     bool // a check or an update runs: the page looks again soon
	Update   bool // the Update button
	Result   string
	ResultOK bool
}

func (ws *Server) updatesView(ctx context.Context, id int, spec host.ServiceSpec) UpdatesView {
	v := UpdatesView{EngineID: id, Name: spec.Name}
	// An update first: the page looks every 3 seconds, and must not start
	// Homebrew beside a build each time.
	ws.svc.mu.Lock()
	if j := ws.svc.jobs[id]; j != nil && j.State == "running" && j.Verb == verbUpdate {
		v.Busy = true
		v.Line = "Updating to " + j.Version + ", started " + j.Since.Format("15:04") + ". " + spec.Name + " keeps running until the restart."
	}
	ws.svc.mu.Unlock()
	if v.Busy {
		u, err := ws.loadUpdate(id)
		v.Controls, v.Daily = err == nil, !u.Off
		return v
	}
	p, err := host.BrewInfo(ctx, ws.runner, spec)
	if errors.Is(err, host.ErrNotBrew) {
		v.Line = spec.Name + " was not installed with Homebrew, so gateway42 cannot check it for updates."
		return v
	}
	u, uerr := ws.loadUpdate(id)
	if uerr != nil {
		slog.Error("engine updates: read", "engine", id, "err", uerr)
		v.Line = "Couldn't read what the last check found."
		return v
	}
	v.Controls, v.Daily = true, !u.Off
	ws.svc.mu.Lock()
	v.Busy = ws.svc.checking == id
	ws.svc.mu.Unlock()
	v.Result, v.ResultOK = u.Result, u.ResultOK

	now := time.Now()
	have := spec.Name + " " + p.Installed
	checked := " · checked " + when(u.CheckedAt, now, time.Local)
	switch {
	case err != nil:
		v.Line = "Couldn't ask Homebrew about " + spec.Name + "."
	case v.Busy:
		v.Line = have + " · checking…"
	case u.CheckedAt.IsZero():
		v.Line = have + " · not checked yet"
	case offeredVersion(u, p) != "":
		v.Offered = u.Available
		v.Line = have + " → " + u.Available + " available" + checked
		v.Blocked = blockedReason(p)
		v.Update = v.Blocked == ""
	case u.Installed == p.Installed || u.Available == p.Installed:
		v.Line = have + " · up to date" + checked
	default: // installed outside gateway42, at a version no check saw
		v.Line = have + " · not checked yet"
	}
	if u.Err != "" && !v.Busy {
		v.Failed = "Couldn't check at " + when(u.TriedAt, now, time.Local) + ": " + u.Err + "."
		if !u.CheckedAt.IsZero() {
			v.Failed += " Last good check: " + when(u.CheckedAt, now, time.Local) + "."
		}
		if v.Offered == "" && err == nil {
			v.Line = have // "up to date" is not known any more
		}
	}
	return v
}

// blockedReason is why Homebrew would not update p; "" when it would.
func blockedReason(p host.BrewPackage) string {
	switch {
	case p.Disabled:
		return "Homebrew has disabled this formula, so it cannot be updated."
	case p.Pinned:
		return "It is pinned in Homebrew, so it stays at this version."
	}
	return ""
}

// handleUpdates is the updates block. Unlike the actions it answers for an
// engine on another machine too, to say why there is nothing to check.
func (ws *Server) handleUpdates(w http.ResponseWriter, r *http.Request) {
	if ws.IsAdmin(r) {
		id, _ := strconv.Atoi(mux.Vars(r)["id"])
		if a := ws.engineAdapter(id); a != nil && !host.IsLocalURL(a.Config().BaseURL) {
			ws.renderFragment(w, "engine-updates", UpdatesView{EngineID: id,
				Line: "This engine is not on this Mac, so gateway42 cannot check it for updates."})
			return
		}
	}
	id, _, spec, ok := ws.serviceTarget(w, r)
	if !ok {
		return
	}
	ws.renderFragment(w, "engine-updates", ws.updatesView(r.Context(), id, spec))
}

func (ws *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	id, _, spec, ok := ws.serviceTarget(w, r)
	if !ok {
		return
	}
	if !ws.startCheck(id, spec) {
		httpx.JSON(w, http.StatusConflict, actionResult{Message: "Another check or update is still running"})
		return
	}
	httpx.JSON(w, http.StatusAccepted, actionResult{OK: true})
}

// handleUpdateDaily turns the daily check on or off. On also checks at once,
// unless a check or an update runs already.
func (ws *Server) handleUpdateDaily(w http.ResponseWriter, r *http.Request) {
	id, _, spec, ok := ws.serviceTarget(w, r)
	if !ok {
		return
	}
	on, err := strconv.ParseBool(r.FormValue("on"))
	if err != nil {
		httpx.JSON(w, http.StatusBadRequest, actionResult{Message: "Say on or off"})
		return
	}
	if err := ws.editUpdate(id, func(u *engineUpdate) { u.Off = !on }); err != nil {
		slog.Error("engine updates: save", "engine", id, "err", err)
		httpx.JSON(w, http.StatusInternalServerError, actionResult{Message: "Could not save the setting"})
		return
	}
	slog.Info("engine admin action", "engine", id, "kind", spec.Name, "action", "daily-update-check", "on", on)
	if on {
		ws.startCheck(id, spec)
	}
	httpx.JSON(w, http.StatusOK, actionResult{OK: true})
}
