package host

import (
	"context"
	"os/exec"
	"reflect"
	"testing"
	"time"
)

// Trimmed real `launchctl print gui/<uid>/com.omlx.serve` output. Nested
// blocks (two tabs) carry their own "state =" lines that must be ignored.
const launchctlPrintSample = `gui/502/com.omlx.serve = {
	active count = 1
	path = /Users/u/Library/LaunchAgents/com.omlx.serve.plist
	type = LaunchAgent
	state = running

	program = /opt/homebrew/bin/omlx
	arguments = {
		/opt/homebrew/bin/omlx
		serve
	}

	stdout path = /Users/u/logs/omlx/omlx.log
	stderr path = /Users/u/logs/omlx/omlx.error.log
	endpoints = {
		state = inactive
	}
	runs = 2
	pid = 40502
}
`

func TestParseLaunchctlPrint(t *testing.T) {
	var a Supervisor
	parseLaunchctlPrint([]byte(launchctlPrintSample), &a)
	if !a.Running || a.PID != 40502 {
		t.Errorf("running/pid = %v/%d, want true/40502", a.Running, a.PID)
	}
	if a.Command != "/opt/homebrew/bin/omlx" {
		t.Errorf("command = %q", a.Command)
	}
	if a.LogPath != "/Users/u/logs/omlx/omlx.error.log" {
		t.Errorf("log = %q, want the stderr path (where uvicorn logs)", a.LogPath)
	}
	if a.Runs != 2 || a.LastExit != -1 {
		t.Errorf("runs %d, last exit %d; want 2 and -1 (not reported)", a.Runs, a.LastExit)
	}
}

func TestActiveSupervisor(t *testing.T) {
	brewUp := Supervisor{Kind: "brew", Installed: true, Loaded: true, Running: true, PID: 10}
	agentUp := Supervisor{Kind: "launchd", Installed: true, Loaded: true, Running: true, PID: 20}
	brewIdle := Supervisor{Kind: "brew", Installed: true}
	agentIdle := Supervisor{Kind: "launchd", Installed: true}

	for _, tc := range []struct {
		name  string
		s     Service
		want  string
		clash bool
	}{
		{"port owner wins (agent)", Service{Brew: brewUp, Agent: agentUp, PortPID: 20}, "launchd", true},
		{"port owner wins (brew)", Service{Brew: brewUp, Agent: agentUp, PortPID: 10}, "brew", true},
		{"only agent loaded", Service{Brew: brewIdle, Agent: agentUp}, "launchd", false},
		{"only brew loaded", Service{Brew: brewUp, Agent: agentIdle}, "brew", false},
		{"nothing loaded, agent installed", Service{Brew: brewIdle, Agent: agentIdle}, "launchd", false},
		{"nothing loaded, brew only", Service{Brew: brewIdle}, "brew", false},
		{"nothing at all", Service{}, "", false},
	} {
		got := ""
		if a := tc.s.Active(); a != nil {
			got = a.Kind
		}
		if got != tc.want {
			t.Errorf("%s: active = %q, want %q", tc.name, got, tc.want)
		}
		if tc.s.Conflict() != tc.clash {
			t.Errorf("%s: conflict = %v, want %v", tc.name, tc.s.Conflict(), tc.clash)
		}
	}
}

// A port held by a process neither supervisor started must be called out:
// starting a supervisor then only gets EADDRINUSE.
func TestForeignPortOwner(t *testing.T) {
	s := Service{Brew: Supervisor{Kind: "brew", Installed: true}, PortPID: 99}
	if !s.ForeignPort() {
		t.Error("pid 99 belongs to no supervisor, want ForeignPort")
	}
	s.Brew.Running, s.Brew.Loaded, s.Brew.PID = true, true, 99
	if s.ForeignPort() {
		t.Error("brew owns the port, ForeignPort should be false")
	}
}

func TestServiceCommands(t *testing.T) {
	agent := Supervisor{Kind: "launchd", Label: "com.omlx.serve", Installed: true,
		PlistFile: "/p/com.omlx.serve.plist"}
	loaded := agent
	loaded.Loaded = true
	brew := Supervisor{Kind: "brew", Label: "sh.brew.omlx", Formula: "omlx", Installed: true}
	const dom = "gui/502"

	for _, tc := range []struct {
		name string
		sup  Supervisor
		verb string
		want [][]string
	}{
		{"brew start", brew, "start", [][]string{{"/b/brew", "services", "start", "omlx"}}},
		{"agent start (not loaded)", agent, "start", [][]string{{"launchctl", "bootstrap", dom, "/p/com.omlx.serve.plist"}}},
		{"agent start (loaded)", loaded, "start", [][]string{{"launchctl", "kickstart", dom + "/com.omlx.serve"}}},
		{"agent stop", loaded, "stop", [][]string{{"launchctl", "bootout", dom + "/com.omlx.serve"}}},
		{"agent stop (not loaded) is a no-op", agent, "stop", nil},
		{"agent restart", loaded, "restart", [][]string{{"launchctl", "kickstart", "-k", dom + "/com.omlx.serve"}}},
		{"agent restart (not loaded) bootstraps", agent, "restart", [][]string{{"launchctl", "bootstrap", dom, "/p/com.omlx.serve.plist"}}},
	} {
		got := Commands(&tc.sup, tc.verb, "/b/brew", dom)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s:\n got %v\nwant %v", tc.name, got, tc.want)
		}
	}
}

// Trimmed real `brew services info omlx --json` output. brew writes null for
// command when it did not record one, which must not stop the rest parsing.
const brewServicesRunning = `[{"name":"omlx","service_name":"homebrew.mxcl.omlx",
"loaded":true,"running":true,"pid":40502,"status":"started","user":"u",
"file":"/Users/u/Library/LaunchAgents/homebrew.mxcl.omlx.plist","command":null,
"log_path":"/Users/u/logs/omlx.log","working_dir":"/opt/homebrew","exit_code":0}]`

// The same, stopped: running is false and brew does record a command.
const brewServicesStopped = `[{"name":"omlx","service_name":"homebrew.mxcl.omlx",
"loaded":true,"running":false,"pid":null,"status":"stopped","user":null,
"file":"/Users/u/Library/LaunchAgents/homebrew.mxcl.omlx.plist",
"command":"/opt/homebrew/opt/omlx/bin/omlx serve","log_path":null,
"working_dir":"/opt/homebrew","exit_code":0}]`

func TestParseBrewServices(t *testing.T) {
	var s Service
	parseBrewServices([]byte(brewServicesRunning), &s)
	b := s.Brew
	// The label is the launchd service name, not the formula name: the two are
	// different strings, and serviceCommands bootstraps by the label.
	if b.Label != "homebrew.mxcl.omlx" {
		t.Errorf("label = %q, want the service name rather than the formula name %q", b.Label, "omlx")
	}
	if !b.Running || !b.Loaded || b.PID != 40502 {
		t.Errorf("running/loaded/pid = %v/%v/%d, want true/true/40502", b.Running, b.Loaded, b.PID)
	}
	if want := "/Users/u/Library/LaunchAgents/homebrew.mxcl.omlx.plist"; b.PlistFile != want {
		t.Errorf("plist = %q, want %q", b.PlistFile, want)
	}
	if b.LogPath != "/Users/u/logs/omlx.log" {
		t.Errorf("log = %q", b.LogPath)
	}
	if b.Command != "" {
		t.Errorf("a null command should leave it empty, got %q", b.Command)
	}

	parseBrewServices([]byte(brewServicesStopped), &s)
	if s.Brew.Running || s.Brew.PID != 0 {
		t.Errorf("stopped service: running/pid = %v/%d, want false/0", s.Brew.Running, s.Brew.PID)
	}
	if !s.Brew.Loaded {
		t.Error("a stopped service is still loaded")
	}
	if want := "/opt/homebrew/opt/omlx/bin/omlx serve"; s.Brew.Command != want {
		t.Errorf("command = %q, want %q", s.Brew.Command, want)
	}
	if s.Brew.LogPath != "" {
		t.Errorf("a null log path should leave it empty, got %q", s.Brew.LogPath)
	}
}

// An empty list, a brew error and a truncated body must all leave the struct
// exactly as it was: the screen then reports "not installed" rather than half
// a service.
func TestParseBrewServicesTolerates(t *testing.T) {
	for _, tc := range []struct{ name, in string }{
		{"empty list", `[]`},
		{"brew error text", "Error: No available formula with the name \"omlx\""},
		{"truncated json", `[{"name":"omlx","running":tr`},
		{"empty output", ``},
	} {
		s := Service{Brew: Supervisor{Label: "kept", PID: 7}}
		parseBrewServices([]byte(tc.in), &s)
		if s.Brew.Label != "kept" || s.Brew.PID != 7 {
			t.Errorf("%s: the struct was changed to %+v", tc.name, s.Brew)
		}
	}
}

// launchdAnswers is a launchctl that gives these answers in turn, the last
// one from then on.
type launchdAnswers struct {
	fakeRunner
	answers []error // nil = it knows the label
	calls   int
}

func (l *launchdAnswers) Output(context.Context, string, ...string) ([]byte, error) {
	err := l.answers[min(l.calls, len(l.answers)-1)]
	l.calls++
	return []byte("gui/501/com.omlx.serve = {\n}\n"), err
}

func TestWaitGone(t *testing.T) {
	_, gone := exec.Command("sh", "-c", "exit 113").Output()
	l := &launchdAnswers{answers: []error{nil, nil, context.DeadlineExceeded, gone}}
	if err := WaitGone(t.Context(), l, agentLabel, 5*time.Second, time.Millisecond); err != nil || l.calls != 4 {
		t.Errorf("err = %v after %d calls, want nil after 4", err, l.calls)
	}
	for name, stuck := range map[string]error{"still known": nil, "never answers": context.DeadlineExceeded} {
		l := &launchdAnswers{answers: []error{stuck}}
		if err := WaitGone(t.Context(), l, agentLabel, 30*time.Millisecond, time.Millisecond); err == nil || l.calls < 2 {
			t.Errorf("%s: err = %v after %d calls, want an error", name, err, l.calls)
		}
	}
}
