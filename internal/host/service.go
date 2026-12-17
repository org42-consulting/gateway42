package host

// The oMLX service on this Mac: which launchd supervisor runs it, and the
// commands that start, stop and restart it. Ported from omlx-manager's
// service screen. Two supervisors can run oMLX, and both bind the same port:
// Homebrew's sh.brew.omlx (via `brew services`) and the hand-written user
// agent com.omlx.serve. Probe reports both, and the verbs act on the one
// that owns the port, so start/stop never hits the wrong one.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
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
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	return cmd.Output()
}

func (execRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	return cmd.CombinedOutput()
}

// Exec is the real Runner.
var Exec Runner = execRunner{}

// agentLabel is the hand-written user LaunchAgent (com.omlx.serve.plist).
const agentLabel = "com.omlx.serve"

// Supervisor is one launchd-managed way of running oMLX.
type Supervisor struct {
	Kind      string // "brew" or "launchd"
	Label     string
	Installed bool // formula installed / agent plist present
	Loaded    bool // registered with launchd
	Running   bool
	PID       int
	PlistFile string
	Command   string
	LogPath   string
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
	Brew      Supervisor // sh.brew.omlx via `brew services`
	Agent     Supervisor // the com.omlx.serve user LaunchAgent
	BrewPath  string
	Version   string // `brew list --versions omlx`
	PortOwner string
	PortPID   int
}

// Active is the supervisor the verbs act on: whichever owns the port, else
// whichever is loaded, else whichever is installed. The user agent wins ties
// because it is the deliberate, hand-installed choice. nil when neither is
// there.
func (s *Service) Active() *Supervisor {
	if s.PortPID > 0 {
		for _, c := range []*Supervisor{&s.Agent, &s.Brew} {
			if c.Running && c.PID == s.PortPID {
				return c
			}
		}
	}
	for _, c := range []*Supervisor{&s.Agent, &s.Brew} {
		if c.Loaded {
			return c
		}
	}
	for _, c := range []*Supervisor{&s.Agent, &s.Brew} {
		if c.Installed {
			return c
		}
	}
	return nil
}

// Conflict reports both supervisors loaded at once: they fight over the port
// and the loser crash-loops on EADDRINUSE.
func (s *Service) Conflict() bool { return s.Brew.Loaded && s.Agent.Loaded }

// ForeignPort reports the port held by a process neither supervisor started
// (e.g. a hand-run `omlx serve`); starting a supervisor would then fail.
func (s *Service) ForeignPort() bool {
	if s.PortPID <= 0 {
		return false
	}
	for _, c := range []*Supervisor{&s.Agent, &s.Brew} {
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
		return [][]string{{brewPath, "services", verb, "omlx"}}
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

// GUIDomain is the launchd domain of this user's agents.
func GUIDomain() string { return "gui/" + strconv.Itoa(os.Getuid()) }

func agentPlistPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "Library", "LaunchAgents", agentLabel+".plist")
}

// Probe runs the detection ladder: the user agent, brew and its omlx
// formula and service state, then who binds port. Each step is independent
// and bounded; a missing tool just leaves its part empty.
func Probe(ctx context.Context, r Runner, port int) Service {
	var s Service
	s.Agent = probeAgent(ctx, r)
	s.Brew = Supervisor{Kind: "brew"}
	s.BrewPath = findBrew(r)
	if s.BrewPath != "" {
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if out, err := r.Output(c, s.BrewPath, "list", "--versions", "omlx"); err == nil && strings.TrimSpace(string(out)) != "" {
			s.Brew.Installed = true
			s.Version = strings.TrimSpace(string(out))
			if out, err := r.Output(c, s.BrewPath, "services", "info", "omlx", "--json"); err == nil {
				parseBrewServices(out, &s)
			}
		}
	}
	s.PortOwner, s.PortPID = portOwner(ctx, r, port)
	return s
}

func probeAgent(ctx context.Context, r Runner) Supervisor {
	a := Supervisor{Kind: "launchd", Label: agentLabel, PlistFile: agentPlistPath()}
	a.Installed = r.Exists(a.PlistFile)
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if out, err := r.Output(c, "launchctl", "print", GUIDomain()+"/"+agentLabel); err == nil {
		a.Loaded = true
		parseLaunchctlPrint(out, &a)
	}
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

func parseBrewServices(out []byte, s *Service) {
	var arr []struct {
		ServiceName string `json:"service_name"`
		Running     bool   `json:"running"`
		Loaded      bool   `json:"loaded"`
		PID         int    `json:"pid"`
		File        string `json:"file"`
		Command     string `json:"command"`
		LogPath     string `json:"log_path"`
	}
	if err := json.Unmarshal(out, &arr); err != nil || len(arr) == 0 {
		return
	}
	a := arr[0]
	b := &s.Brew
	b.Label, b.Running, b.Loaded, b.PID = a.ServiceName, a.Running, a.Loaded, a.PID
	b.PlistFile, b.Command, b.LogPath = a.File, a.Command, a.LogPath
}

// parseLaunchctlPrint reads the top-level properties of `launchctl print`
// (one tab deep; nested blocks repeat keys such as "state" and are skipped).
func parseLaunchctlPrint(out []byte, a *Supervisor) {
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

// portOwner finds who binds port (lsof -F fields).
func portOwner(ctx context.Context, r Runner, port int) (string, int) {
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := r.Output(c, "lsof", "-nP", "-iTCP:"+strconv.Itoa(port), "-sTCP:LISTEN", "-F", "pc")
	if err != nil {
		return "", 0
	}
	var cmd string
	var pid int
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "p") {
			pid, _ = strconv.Atoi(line[1:])
		}
		if strings.HasPrefix(line, "c") {
			cmd = line[1:]
		}
	}
	return cmd, pid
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
