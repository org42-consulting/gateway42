package web

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"gateway42/internal/engine"
	"gateway42/internal/host"
	"gateway42/internal/httpx"
	"gateway42/internal/omlx"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"
)

// The Engines page's Service tab (phase 5 of the oMLX control plane): the
// engine's service on this Mac, for a kind gateway42 runs (oMLX, mfluxible;
// see engine.Kind.Service). Only for an engine whose base URL is local:
// acting on a local process for a remote engine would be wrong.

// serviceState is the Service tab's per-server state: one action at a time
// (host-wide: launchd and brew are this Mac's, whichever engine asks), each
// engine's background job (see jobs.go), the folder of each oMLX engine's
// models, and the last log path a probe found.
type serviceState struct {
	mu      sync.Mutex
	busy    bool
	jobs    map[int]*serviceJob
	logPath map[int]string
	models  map[int]modelsDirAt
	// checking is the engine whose update check runs, 0 = none (see
	// engine_updates.go).
	checking int
}

type modelsDirAt struct {
	dir string
	at  time.Time
}

func newServiceState() *serviceState {
	return &serviceState{jobs: map[int]*serviceJob{}, logPath: map[int]string{}, models: map[int]modelsDirAt{}}
}

// modelsDirTTL: where oMLX keeps its models changes rarely.
const modelsDirTTL = 5 * time.Minute

// modelsDir is the folder whose volume the supervisor card measures: engine a's
// first model folder (model.model_dirs, else model.model_dir), or "" when oMLX
// does not say.
func (ws *Server) modelsDir(ctx context.Context, id int, a *engine.OpenAICompatAdapter) string {
	ws.svc.mu.Lock()
	m, ok := ws.svc.models[id]
	ws.svc.mu.Unlock()
	if ok && time.Since(m.at) < modelsDirTTL {
		return m.dir
	}
	dir := ""
	if raw, err := omlx.GlobalSettings(ctx, a); err == nil {
		model, _ := raw["model"].(map[string]any)
		if dirs, _ := model["model_dirs"].([]any); len(dirs) > 0 {
			dir, _ = dirs[0].(string)
		}
		if dir == "" {
			dir, _ = model["model_dir"].(string)
		}
		if dir != "" {
			ws.svc.mu.Lock()
			ws.svc.models[id] = modelsDirAt{dir, time.Now()}
			ws.svc.mu.Unlock()
		}
	}
	return dir
}

// serviceTarget resolves {id} to a local engine of a kind gateway42 runs,
// and how that kind is run, answering 401 or 404 itself when it cannot.
func (ws *Server) serviceTarget(w http.ResponseWriter, r *http.Request) (int, *engine.OpenAICompatAdapter, host.ServiceSpec, bool) {
	if !ws.IsAdmin(r) {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
		return 0, nil, host.ServiceSpec{}, false
	}
	id, _ := strconv.Atoi(mux.Vars(r)["id"])
	a := ws.engineAdapter(id)
	var spec *host.ServiceSpec
	if a != nil {
		spec = engine.KindOf(a.Config().Type).Service
	}
	if spec == nil {
		httpx.JSON(w, http.StatusNotFound, map[string]string{"error": "gateway42 does not run this engine"})
		return 0, nil, host.ServiceSpec{}, false
	}
	if !host.IsLocalURL(a.Config().BaseURL) {
		httpx.JSON(w, http.StatusNotFound, actionResult{Message: "This engine is not on this Mac"})
		return 0, nil, host.ServiceSpec{}, false
	}
	return id, a, *spec, true
}

// homePath is p with a leading "~/" read as the home folder.
func (ws *Server) homePath(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok && ws.home != "" {
		return filepath.Join(ws.home, rest)
	}
	return p
}

// portOf is the TCP port of an engine's base URL (see host.PortOf).
func portOf(baseURL string) int { return host.PortOf(baseURL) }

// omlxUp reports whether engine a answers /health (oMLX and mfluxible both
// have one).
func omlxUp(ctx context.Context, a *engine.OpenAICompatAdapter) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	resp, err := engine.OMLXRequest(ctx, a, http.MethodGet, "/health", nil)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// errHealthWait: /health did not reach the wanted state in time.
var errHealthWait = errors.New("health wait timed out")

// waitHealth polls /health every tick until it answers (wantUp) or stops
// answering, for at most wait. Once ctx is done /health cannot be asked, and a
// failed ask is not proof that oMLX stopped, so that is a timeout too.
func waitHealth(ctx context.Context, a *engine.OpenAICompatAdapter, wantUp bool, wait, tick time.Duration) error {
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		if ctx.Err() != nil {
			return errHealthWait
		}
		if omlxUp(ctx, a) == wantUp && ctx.Err() == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return errHealthWait
		case <-deadline.C:
			return errHealthWait
		case <-time.After(tick):
		}
	}
}

// ServiceView is what the supervisor card and the engine header's controls
// show. Up is set by the header only (the supervisor card does not need it).
type ServiceView struct {
	EngineID int
	Spec     host.ServiceSpec // how this kind of engine is run
	Svc      host.Service
	Active   *host.Supervisor
	Port     int
	Up       bool
	Busy     bool        // an action runs, here or on this engine in the background
	Job      *serviceJob // this engine's background job, while it runs and a minute after

	// Where the models are and how full that volume is: it may not be the one
	// the System page reads. Set for the supervisor card only.
	ModelsDir            string
	ModelsUsed, ModelsOf int64 // ModelsOf <= 0 = unknown
}

func (ws *Server) handleServiceTab(w http.ResponseWriter, r *http.Request) {
	data, ok := ws.enginesPageData(w, r, "service")
	if !ok {
		return
	}
	ws.renderPage(w, "engines", data)
}

func (ws *Server) handleServiceStatus(w http.ResponseWriter, r *http.Request) {
	id, a, spec, ok := ws.serviceTarget(w, r)
	if !ok {
		return
	}
	v := ws.serviceView(r, id, portOf(a.Config().BaseURL), spec)
	if a.Config().Type == engine.TypeOMLX { // only oMLX says where its models are
		v.ModelsDir = ws.modelsDir(r.Context(), id, a)
	}
	if v.ModelsDir != "" {
		v.ModelsUsed, v.ModelsOf = host.Disk(v.ModelsDir)
	}
	ws.renderFragment(w, "service-status", &v)
}

// serviceView probes this Mac's supervisor for the engine on port, run as
// spec says, and remembers its log for the log section.
func (ws *Server) serviceView(r *http.Request, id, port int, spec host.ServiceSpec) ServiceView {
	v := ServiceView{EngineID: id, Spec: spec, Svc: host.Probe(r.Context(), ws.runner, spec, port), Port: port}
	v.Active = v.Svc.Active()
	ws.svc.mu.Lock()
	v.Busy = ws.svc.busy
	if j := ws.svc.jobs[id]; j != nil {
		switch c := *j; {
		case j.State == "running":
			v.Busy, v.Job = true, &c
		case time.Since(j.Ended) < jobShown:
			v.Job = &c
		default:
			delete(ws.svc.jobs, id)
		}
	}
	if v.Active != nil && v.Active.LogPath != "" {
		ws.svc.logPath[id] = v.Active.LogPath
	}
	ws.svc.mu.Unlock()
	return v
}

// LogLine is one log entry as the page shows it, secrets masked.
type LogLine struct {
	Time, Name, Logger, Msg, Cont string
	Level                         int
}

// LogView is the Host & logs tab's log section.
type LogView struct {
	Path         string
	Lines        []LogLine
	Shown, Total int
	Quiet        int // status checks left out (see host.ServiceSpec.Quiet)
	Err          string
	Levels       []LevelCount
	// Short: the engine page's tail, the last logShortLines entries at info
	// and up, without levels; the Logs page has the rest.
	Short bool
	// Grouped: Groups instead of Lines, the same problem once with a count.
	Grouped bool
	Groups  []GroupRow
}

// GroupRow is one repeated problem in the log.
type GroupRow struct {
	Count, Level                  int
	Span, Name, Logger, Msg, Hint string
}

// LevelCount is one entry of the log's level list: how many entries that
// minimum level shows for the current search, before the display cap.
type LevelCount struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	N     int    `json:"n"`
	On    bool   `json:"on"`
}

// logLevels are the level list's entries, lowest first.
var logLevels = []struct {
	Key, Label string
	Level      int
}{
	{"debug", "All", host.LevelDebug},
	{"info", "Info and up", host.LevelInfo},
	{"warning", "Warnings and up", host.LevelWarning},
	{"error", "Errors", host.LevelError},
}

// levelCounts counts entries (already searched) at or above each level.
func levelCounts(entries []host.LogEntry, chosen int) []LevelCount {
	out := make([]LevelCount, len(logLevels))
	for i, l := range logLevels {
		out[i] = LevelCount{Key: l.Key, Label: l.Label, On: l.Level == chosen}
		for _, e := range entries {
			if e.Level >= l.Level {
				out[i].N++
			}
		}
	}
	return out
}

// logLines is the last limit entries as the log shows them, and how many.
func logLines(entries []host.LogEntry, limit int) ([]LogLine, int) {
	entries = entries[len(entries)-min(len(entries), limit):]
	out := make([]LogLine, 0, len(entries))
	for _, e := range entries {
		out = append(out, LogLine{Time: e.Time, Name: e.Name, Logger: e.Logger, Level: e.Level,
			Msg: e.Msg, Cont: strings.Join(e.Cont, "\n")})
	}
	return out, len(out)
}

// logTailLines and logTailBytes bound what the log section reads and shows;
// logShortLines is the engine page's tail.
const (
	logShortLines = 20
	logTailLines  = 200
	logGroupRows  = 50
	logTailBytes  = 1 << 20
)

// serverLogPath is the log to show for engine a: for oMLX its own
// server.log; else the supervisor's log the last status probe found, else
// (the log can load before the status does) the one a probe of its own finds,
// else the log spec names.
func (ws *Server) serverLogPath(ctx context.Context, id int, a *engine.OpenAICompatAdapter, spec host.ServiceSpec) string {
	p := ws.homePath(spec.LogPath)
	if a.Config().Type == engine.TypeOMLX {
		if ws.omlxLogPath != "" {
			return ws.omlxLogPath
		}
		home, _ := os.UserHomeDir()
		p = filepath.Join(home, ".omlx", "logs", "server.log")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	ws.svc.mu.Lock()
	lp := ws.svc.logPath[id]
	ws.svc.mu.Unlock()
	if lp != "" {
		return lp
	}
	svc := host.Probe(ctx, ws.runner, spec, portOf(a.Config().BaseURL))
	if sup := svc.Active(); sup != nil && sup.LogPath != "" {
		ws.svc.mu.Lock()
		ws.svc.logPath[id] = sup.LogPath
		ws.svc.mu.Unlock()
		return sup.LogPath
	}
	return p
}

func logLevel(s string) int {
	switch s {
	case "debug":
		return host.LevelDebug
	case "warning":
		return host.LevelWarning
	case "error":
		return host.LevelError
	}
	return host.LevelInfo
}

func (ws *Server) handleServiceLog(w http.ResponseWriter, r *http.Request) {
	id, a, spec, ok := ws.serviceTarget(w, r)
	if !ok {
		return
	}
	v := LogView{Path: ws.serverLogPath(r.Context(), id, a, spec)}
	entries, err := host.ReadLog(v.Path, logTailBytes)
	if err != nil {
		v.Err = "Cannot read " + v.Path + ": " + err.Error()
		if os.IsNotExist(err) {
			v.Err = "No log at " + v.Path
		}
	} else {
		// Status checks first: they are most of an image engine's log and
		// would push its renders out of the tail and the counts.
		entries, v.Quiet = host.DropQuiet(entries, spec.Quiet)
		v.Total = len(entries)
		// Mask first: the filter must see what the page shows, or its match
		// count could confirm a logged key one typed character at a time.
		for i := range entries {
			entries[i].Msg = host.MaskSecrets(entries[i].Msg)
			for j := range entries[i].Cont {
				entries[i].Cont[j] = host.MaskSecrets(entries[i].Cont[j])
			}
		}
		if v.Short = r.URL.Query().Get("short") == "1"; v.Short {
			v.Lines, v.Shown = logLines(host.FilterLog(entries, host.LevelInfo, ""), logShortLines)
			ws.renderFragment(w, "service-log", &v)
			return
		}
		lvl := logLevel(r.URL.Query().Get("level"))
		entries = host.FilterLog(entries, host.LevelDebug, r.URL.Query().Get("q"))
		v.Levels = levelCounts(entries, lvl)
		if v.Grouped = r.URL.Query().Get("group") == "1"; v.Grouped {
			groups := host.GroupLog(entries, lvl)
			for _, g := range groups[:min(len(groups), logGroupRows)] {
				v.Groups = append(v.Groups, GroupRow{Count: g.Count, Level: g.Level, Span: g.Span(), Name: g.Name,
					Logger: g.Logger, Msg: g.Example, Hint: g.Hint()})
			}
		} else {
			v.Lines, v.Shown = logLines(host.FilterLog(entries, lvl, ""), logTailLines)
		}
	}
	ws.renderFragment(w, "service-log", &v)
}

func (ws *Server) handleServiceAction(w http.ResponseWriter, r *http.Request) {
	id, a, spec, ok := ws.serviceTarget(w, r)
	if !ok {
		return
	}
	verb := mux.Vars(r)["verb"]
	if verb != "start" && verb != "stop" && verb != "restart" {
		httpx.JSON(w, http.StatusBadRequest, actionResult{Message: "Unknown action"})
		return
	}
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

	// The action outlives a closed tab: launchd is told to act either way,
	// so the wait is bounded by svcWait, not by the request.
	ctx, cancel := context.WithTimeout(context.Background(), ws.svcWait+90*time.Second)
	defer cancel()
	svc := host.Probe(ctx, ws.runner, spec, portOf(a.Config().BaseURL))
	if svc.Unread {
		// Acting on what did answer could start a second one beside the first.
		tools := "launchctl"
		if spec.BrewFormula != "" {
			tools = "brew or launchctl"
		}
		httpx.JSON(w, http.StatusServiceUnavailable, actionResult{Message: tools + " did not answer, so gateway42 cannot tell how " + spec.Name + " is run on this Mac. Try again."})
		return
	}
	sup := svc.Active()
	if sup == nil {
		runs := "No launchd agent runs "
		if spec.BrewFormula != "" {
			runs = "No Homebrew service or launchd agent runs "
		}
		httpx.JSON(w, http.StatusConflict, actionResult{Message: runs + spec.Name + " on this Mac"})
		return
	}
	if verb != "stop" && svc.ForeignPort() {
		httpx.JSON(w, http.StatusConflict, actionResult{Message: fmt.Sprintf("Port %d is held by %s (pid %d), which no supervisor started: stop that first",
			portOf(a.Config().BaseURL), svc.PortOwner, svc.PortPID)})
		return
	}
	cmds := host.Commands(sup, verb, svc.BrewPath, host.GUIDomain())
	if len(cmds) == 0 {
		httpx.JSON(w, http.StatusOK, actionResult{OK: true, Message: "Nothing to do: the " + sup.Noun() + " is not loaded"})
		return
	}
	err := host.RunCommands(ctx, ws.runner, cmds)
	slog.Info("engine admin action", "engine", id, "kind", spec.Name, "action", "service-"+verb, "target", sup.Label, "ok", err == nil)
	ws.omlx.Invalidate(id)
	if err != nil {
		httpx.JSON(w, http.StatusBadGateway, actionResult{Message: err.Error()})
		return
	}
	// The monitor tells what the admin did here from an outage. The engine
	// counts as stopped from when launchd took the command, so a stop whose
	// wait times out is still the admin's. A start or restart ends that only
	// when its wait is over: loading models is not an outage, and not
	// answering after the wait is one.
	if ws.monitor != nil && verb != "start" {
		ws.monitor.RecordAdminStop(id)
	}

	wantUp := verb != "stop"
	start := time.Now()
	err = waitHealth(ctx, a, wantUp, ws.svcWait, ws.svcTick)
	if ws.monitor != nil && wantUp {
		ws.monitor.ClearAdminStop(id)
	}
	if err != nil && wantUp && ws.startWait(spec) > ws.svcWait {
		// Not an outage yet: this kind may take far longer to come up.
		ws.handOver(id, a, spec, *sup, verb, start)
		httpx.JSON(w, http.StatusOK, actionResult{OK: true, Message: fmt.Sprintf(
			"%s is starting. A first start downloads and prepares the image model, which can take up to %s. This page says when it answers.",
			spec.Name, waitWords(ws.startWait(spec)))})
		return
	}
	if err != nil {
		msg := fmt.Sprintf("%s did not answer within %s — check the log below", spec.Name, ws.svcWait.Round(time.Second))
		if !wantUp {
			msg = fmt.Sprintf("%s still answers after %s — check the service status", spec.Name, ws.svcWait.Round(time.Second))
		}
		httpx.JSON(w, http.StatusGatewayTimeout, actionResult{Message: msg})
		return
	}
	took := time.Since(start).Round(100 * time.Millisecond)
	ws.omlx.Invalidate(id)
	if ws.monitor != nil {
		// Read the box now, not at the next tick: the dashboard refreshes
		// when this answers and must not show the state from before.
		ws.monitor.Refresh(ctx)
	}
	if !wantUp {
		msg := spec.Name + " stopped. It stays down until it is started again."
		// brew waits for launchd itself; bootout does not.
		if sup.Kind == "launchd" && host.WaitGone(ctx, ws.runner, sup.Label, ws.svcWait, ws.svcTick) != nil {
			msg = spec.Name + " stopped, but launchd has not finished. Wait a minute before starting it again."
		}
		httpx.JSON(w, http.StatusOK, actionResult{OK: true, Message: msg})
		return
	}
	httpx.JSON(w, http.StatusOK, actionResult{OK: true, Message: fmt.Sprintf("%s is answering (%s after the %s)", spec.Name, took, verb)})
}

// handleServiceLogDownload serves the whole current server log as a file,
// every line masked as the page masks it: a downloaded log gets attached to
// tickets and chats, and a key in it should not travel. It streams line by
// line, so a large log is never held in memory.
func (ws *Server) handleServiceLogDownload(w http.ResponseWriter, r *http.Request) {
	id, a, spec, ok := ws.serviceTarget(w, r)
	if !ok {
		return
	}
	path := ws.serverLogPath(r.Context(), id, a, spec)
	f, err := os.Open(path)
	if err != nil {
		msg := "Cannot read " + path + ": " + err.Error()
		if os.IsNotExist(err) {
			msg = "No log at " + path
		}
		http.Error(w, msg, http.StatusNotFound)
		return
	}
	defer f.Close()
	name := strings.ToLower(spec.Name) + "-" + strings.TrimSuffix(filepath.Base(path), ".log") + "-" + time.Now().Format("20060102-150405") + ".log"
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	br := bufio.NewReaderSize(f, 64*1024)
	bw := bufio.NewWriterSize(w, 64*1024)
	defer func() { _ = bw.Flush() }() // fails only when the browser went away
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			if _, werr := bw.WriteString(host.MaskSecrets(line)); werr != nil {
				return // the browser went away
			}
		}
		if err != nil {
			if err != io.EOF {
				slog.Warn("server log download cut short", "engine", id, "err", err)
			}
			return
		}
	}
}
