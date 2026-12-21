package host

// An engine's service on this Mac: which launchd supervisor runs it, and the
// commands that start, stop and restart it. Ported from omlx-manager's
// service screen. A ServiceSpec says where to look: oMLX runs under
// Homebrew's sh.brew.omlx (via `brew services`) or the hand-written user
// agent com.omlx.serve; mfluxible under the installer's nl.org42.mfluxible
// (or an older com.mfluxible.serve). They bind the same port, so Probe
// reports every one it finds, and the verbs act on the one that owns the
// port: start/stop never hits the wrong one.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Runner finds and runs the host's tools. Output returns stdout only, for
// parsing; Run returns combined output, for the service verbs, where what a
// failing tool said is the whole report. LookPath and Exists are here too, so
// that a fake stands in for the whole machine: tests never touch this Mac's
// launchd, and do not depend on what is installed where they run.
type Runner interface {
	LookPath(name string) (string, error)
	Exists(path string) bool
	Output(ctx context.Context, name string, args ...string) ([]byte, error)
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

type execRunner struct{}

func (execRunner) LookPath(name string) (string, error) { return exec.LookPath(name) }

func (execRunner) Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (execRunner) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := command(ctx, name, args).Output()
	return out, finished(err)
}

func (execRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := command(ctx, name, args).CombinedOutput()
	return out, finished(err)
}

// command is a tool that is given up two seconds after ctx ends or it exits,
// even when a child of its own still holds the output open.
func command(ctx context.Context, name string, args []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

// finished drops the error for a tool that exited well and left such a child.
func finished(err error) error {
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	return err
}

// Exec is the real Runner.
var Exec Runner = execRunner{}

// agentLabel is the hand-written user LaunchAgent (com.omlx.serve.plist).
const agentLabel = "com.omlx.serve"

// ServiceSpec is how one kind of engine is run on this Mac.
type ServiceSpec struct {
	Name        string         // how the copy names it: "oMLX"
	BrewFormula string         // the Homebrew formula; "" = no Homebrew service
	Agents      []string       // user LaunchAgent labels, preferred first
	LogPath     string         // when launchd does not name one; "~" is the home folder
	StartWait   time.Duration  // how long a start may take; 0 = the action's own wait
	Quiet       *regexp.Regexp // log entries left out of the view (see DropQuiet); nil = none
	// Helpers are programs the engine starts and stops by itself. They have no
	// service: only Name and BrewFormula are set, for their updates.
	Helpers []ServiceSpec
}

// OMLXService is oMLX: Homebrew's service, or the hand-written agent. It runs
// some models through Splash, which is a formula of its own.
var OMLXService = ServiceSpec{Name: "oMLX", BrewFormula: "omlx", Agents: []string{agentLabel},
	Helpers: []ServiceSpec{{Name: "Splash", BrewFormula: "splash"}}}

// MfluxibleService is mfluxible under the installer's agent. A first start
// downloads and quantizes the model: the installer waits 30 minutes for it.
// Its log is uvicorn's, nine lines in ten status checks from this Mac.
var MfluxibleService = ServiceSpec{
	Name:      "mfluxible",
	Agents:    []string{"nl.org42.mfluxible", "com.mfluxible.serve"},
	LogPath:   "~/Library/Logs/mfluxible.log",
	StartWait: 30 * time.Minute,
	Quiet:     regexp.MustCompile(`^127\.0\.0\.1:\d+ - "GET /(health|v1/models|metrics) HTTP/[0-9.]+" (200|404)\b`),
}

// Supervisor is one launchd-managed way of running an engine.
type Supervisor struct {
	Kind      string // "brew" or "launchd"
	Label     string
	Formula   string // the Homebrew formula (brew only)
	Installed bool   // formula installed / agent plist present
	Loaded    bool   // registered with launchd
	Running   bool
	PID       int
	PlistFile string
	Command   string
	LogPath   string
	// Runs is how often launchd started it, LastExit how its last run
	// ended; -1 when launchd did not say.
	Runs, LastExit int
}

// Noun names the supervisor for people.
func (s *Supervisor) Noun() string {
	if s.Kind == "brew" {
		return "Homebrew service"
	}
	return "launchd agent"
}

// Service is what Probe found on this Mac.
type Service struct {
	Brew      Supervisor   // the Homebrew service, via `brew services`
	Agent     Supervisor   // the first agent label found: loaded, else installed
	Extra     []Supervisor // other agent labels found
	BrewPath  string
	Version   string // `brew list --versions <formula>`
	PortOwner string
	PortPID   int
	// Unread: a tool gave no answer, so what is empty here may exist all the
	// same. "There is none" is an answer.
	Unread bool
}

// all is every supervisor, in the order ties are settled: the agents first
// (the deliberate, hand-installed choice), then Homebrew.
func (s *Service) all() []*Supervisor {
	out := []*Supervisor{&s.Agent}
	for i := range s.Extra {
		out = append(out, &s.Extra[i])
	}
	return append(out, &s.Brew)
}

// Active is the supervisor the verbs act on: whichever owns the port, else
// whichever is loaded, else whichever is installed. nil when none is there.
func (s *Service) Active() *Supervisor {
	if s.PortPID > 0 {
		for _, c := range s.all() {
			if c.Running && c.PID == s.PortPID {
				return c
			}
		}
	}
	for _, c := range s.all() {
		if c.Loaded {
			return c
		}
	}
	for _, c := range s.all() {
		if c.Installed {
			return c
		}
	}
	return nil
}

// Conflict reports two supervisors loaded at once: they fight over the port
// and the loser crash-loops on EADDRINUSE.
func (s *Service) Conflict() bool {
	n := 0
	for _, c := range s.all() {
		if c.Loaded {
			n++
		}
	}
	return n > 1
}

// ConflictNames names the supervisors loaded at once, for the alert.
func (s *Service) ConflictNames() string {
	var names []string
	for _, c := range s.all() {
		switch {
		case !c.Loaded:
		case c.Kind == "brew":
			names = append(names, "Homebrew")
		default:
			names = append(names, c.Label)
		}
	}
	if s.Brew.Loaded && len(names) == 2 {
		return "Homebrew and the launchd agent"
	}
	return strings.Join(names, " and ")
}

// ForeignPort reports the port held by a process no supervisor started
// (e.g. a hand-run `omlx serve`); starting a supervisor would then fail.
func (s *Service) ForeignPort() bool {
	if s.PortPID <= 0 {
		return false
	}
	for _, c := range s.all() {
		if c.Running && c.PID == s.PortPID {
			return false
		}
	}
	return true
}

// Commands builds the command lines for verb (start|stop|restart) on sup.
// launchd verbs depend on whether the agent is loaded: start bootstraps it
// from its plist, or kickstarts an already-loaded one; stop boots it out
// (killing it would only make KeepAlive respawn it). nil when there is
// nothing to run.
func Commands(sup *Supervisor, verb, brewPath, domain string) [][]string {
	if sup == nil {
		return nil
	}
	if sup.Kind == "brew" {
		if brewPath == "" {
			return nil
		}
		if sup.Formula == "" {
			return nil
		}
		return [][]string{{brewPath, "services", verb, sup.Formula}}
	}
	target := domain + "/" + sup.Label
	bootstrap := [][]string{{"launchctl", "bootstrap", domain, sup.PlistFile}}
	switch verb {
	case "start":
		if sup.Loaded {
			return [][]string{{"launchctl", "kickstart", target}}
		}
		return bootstrap
	case "stop":
		if sup.Loaded {
			return [][]string{{"launchctl", "bootout", target}}
		}
		return nil
	case "restart":
		if sup.Loaded {
			return [][]string{{"launchctl", "kickstart", "-k", target}}
		}
		return bootstrap
	}
	return nil
}

// serviceTimeout bounds one brew or launchctl call.
const serviceTimeout = 60 * time.Second

// RunCommands runs cmds in order, stopping at the first failure and quoting
// what the tool said: "exit status 5" alone does not tell anyone that
// launchd already had the label loaded.
func RunCommands(ctx context.Context, r Runner, cmds [][]string) error {
	for _, argv := range cmds {
		cctx, cancel := context.WithTimeout(ctx, serviceTimeout)
		out, err := r.Run(cctx, argv[0], argv[1:]...)
		cancel()
		if err != nil {
			msg := strings.TrimSpace(string(out))
			if msg == "" {
				msg = "no output"
			}
			return fmt.Errorf("%s: %v: %s", strings.Join(argv[:min(2, len(argv))], " "), err, msg)
		}
	}
	return nil
}

// WaitGone waits until launchd no longer knows label, asking every tick for
// at most wait. bootout returns before its work is done, and an agent started
// again in between fails. A launchctl that gives no answer is asked again: only
// "no such service" is gone.
func WaitGone(ctx context.Context, r Runner, label string, wait, tick time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for {
		_, err := r.Output(ctx, "launchctl", "print", GUIDomain()+"/"+label)
		var exit *exec.ExitError
		if ctx.Err() == nil && errors.As(err, &exit) && exit.ExitCode() > 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("launchd still knows %s after %s", label, wait)
		case <-time.After(tick):
		}
	}
}

// GUIDomain is the launchd domain of this user's agents.
func GUIDomain() string { return "gui/" + strconv.Itoa(os.Getuid()) }

func agentPlistPath(label string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "Library", "LaunchAgents", label+".plist")
}

// Probe runs the detection ladder for spec: its user agents, brew and its
// formula and service state, then who binds port. Each step is independent
// and bounded; a missing tool just leaves its part empty, and one that gave no
// answer also sets Unread.
func Probe(ctx context.Context, r Runner, spec ServiceSpec, port int) Service {
	var s Service
	var found []Supervisor
	for _, label := range spec.Agents {
		a := probeAgent(ctx, r, label, &s)
		if a.Installed || a.Loaded {
			found = append(found, a)
		}
	}
	switch i := slices.IndexFunc(found, func(a Supervisor) bool { return a.Loaded }); {
	case i >= 0:
		s.Agent = found[i]
		s.Extra = slices.Delete(found, i, i+1)
	case len(found) > 0:
		s.Agent, s.Extra = found[0], found[1:]
	case len(spec.Agents) > 0:
		s.Agent = Supervisor{Kind: "launchd", Label: spec.Agents[0], PlistFile: agentPlistPath(spec.Agents[0]), Runs: -1, LastExit: -1}
	}
	s.Brew = Supervisor{Kind: "brew", Formula: spec.BrewFormula, Runs: -1, LastExit: -1}
	if spec.BrewFormula != "" {
		s.BrewPath = findBrew(r)
	}
	if s.BrewPath != "" {
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		out, err := r.Output(c, s.BrewPath, "list", "--versions", spec.BrewFormula)
		if noAnswer(c, err) || brewError(err) {
			s.Unread = true
		} else if err == nil && strings.TrimSpace(string(out)) != "" {
			s.Brew.Installed = true
			s.Version = strings.TrimSpace(string(out))
			out, err := r.Output(c, s.BrewPath, "services", "info", spec.BrewFormula, "--json")
			if err != nil || !parseBrewServices(out, &s) {
				s.Unread = true
			}
		}
	}
	probePort(ctx, r, port, &s)
	return s
}

// noAnswer tells a tool that was cut off or could not run from one that said
// no: launchctl, lsof and brew list exit non-zero for "there is none". A tool
// that is not installed has nothing to find.
func noAnswer(ctx context.Context, err error) bool {
	if err == nil || errors.Is(err, exec.ErrNotFound) {
		return false
	}
	var exit *exec.ExitError
	return ctx.Err() != nil || !errors.As(err, &exit) || exit.ExitCode() < 0
}

// brewError reports an error of brew's own, which exits like "not installed"
// does but says so.
func brewError(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && strings.Contains(string(exit.Stderr), "Error:")
}

// ReadAgent is what launchd knows about the user agent label now; ok is
// false when launchctl did not answer.
func ReadAgent(ctx context.Context, r Runner, label string) (Supervisor, bool) {
	var s Service
	a := probeAgent(ctx, r, label, &s)
	return a, !s.Unread
}

// probeAgent reads the user agent label: its plist, and what launchd knows.
func probeAgent(ctx context.Context, r Runner, label string, s *Service) Supervisor {
	a := Supervisor{Kind: "launchd", Label: label, PlistFile: agentPlistPath(label), Runs: -1, LastExit: -1}
	a.Installed = r.Exists(a.PlistFile)
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := r.Output(c, "launchctl", "print", GUIDomain()+"/"+label)
	if err != nil {
		s.Unread = s.Unread || noAnswer(c, err)
		return a
	}
	a.Loaded = true
	parseLaunchctlPrint(out, &a)
	return a
}

func findBrew(r Runner) string {
	for _, p := range []string{"/opt/homebrew/bin/brew", "/usr/local/bin/brew"} {
		if _, err := r.LookPath(p); err == nil {
			return p
		}
	}
	if p, err := r.LookPath("brew"); err == nil {
		return p
	}
	return ""
}

// parseBrewServices reads brew's service list into s.Brew and reports whether
// out was one; an empty list is.
func parseBrewServices(out []byte, s *Service) bool {
	var arr []struct {
		ServiceName string `json:"service_name"`
		Running     bool   `json:"running"`
		Loaded      bool   `json:"loaded"`
		PID         int    `json:"pid"`
		File        string `json:"file"`
		Command     string `json:"command"`
		LogPath     string `json:"log_path"`
	}
	if err := json.Unmarshal(out, &arr); err != nil {
		return false
	}
	if len(arr) == 0 {
		return true
	}
	a := arr[0]
	b := &s.Brew
	b.Label, b.Running, b.Loaded, b.PID = a.ServiceName, a.Running, a.Loaded, a.PID
	b.PlistFile, b.Command, b.LogPath = a.File, a.Command, a.LogPath
	return true
}

// parseLaunchctlPrint reads the top-level properties of `launchctl print`
// (one tab deep; nested blocks repeat keys such as "state" and are skipped).
func parseLaunchctlPrint(out []byte, a *Supervisor) {
	a.Runs, a.LastExit = -1, -1
	for _, line := range strings.Split(string(out), "\n") {
		if !strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "\t\t") {
			continue
		}
		k, v, ok := strings.Cut(strings.TrimSpace(line), " = ")
		if !ok {
			continue
		}
		switch k {
		case "state":
			a.Running = v == "running"
		case "pid":
			a.PID, _ = strconv.Atoi(v)
		case "runs":
			if n, err := strconv.Atoi(v); err == nil {
				a.Runs = n
			}
		case "last exit code":
			if n, err := strconv.Atoi(v); err == nil {
				a.LastExit = n
			}
		case "program":
			a.Command = v
		case "path":
			if a.PlistFile == "" {
				a.PlistFile = v
			}
		case "stderr path":
			a.LogPath = v // uvicorn logs to stderr
		case "stdout path":
			if a.LogPath == "" {
				a.LogPath = v
			}
		}
	}
}

// probePort finds who binds port (lsof -F fields).
func probePort(ctx context.Context, r Runner, port int, s *Service) {
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := r.Output(c, "lsof", "-nP", "-iTCP:"+strconv.Itoa(port), "-sTCP:LISTEN", "-F", "pc")
	if err != nil {
		s.Unread = s.Unread || noAnswer(c, err)
		return
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "p") {
			s.PortPID, _ = strconv.Atoi(line[1:])
		}
		if strings.HasPrefix(line, "c") {
			s.PortOwner = line[1:]
		}
	}
}

// PortOf is the TCP port of an engine's base URL. Like the adapter, it reads a
// URL without a scheme as http; a URL without a port means the scheme's
// default; anything unreadable falls back to oMLX's default, 8000.
func PortOf(baseURL string) int {
	raw := strings.TrimSpace(baseURL)
	if raw == "" {
		return 8000
	}
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return 8000
	}
	if n, err := strconv.Atoi(u.Port()); err == nil {
		return n
	}
	if u.Scheme == "https" {
		return 443
	}
	return 80
}

// IsLocalURL reports whether raw points at this machine. Only then may the
// gateway act on the local oMLX service for it.
func IsLocalURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch h := u.Hostname(); h {
	case "localhost", "127.0.0.1", "::1":
		return true
	default:
		return strings.HasSuffix(h, ".localhost")
	}
}
