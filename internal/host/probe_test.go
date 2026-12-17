package host

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// fakeRunner answers commands from a table keyed by the joined command line,
// or fails them with the error in fail; anything else fails like a missing
// tool. Only the tools in path are installed, and no file exists. Run calls
// are recorded.
type fakeRunner struct {
	path []string
	out  map[string]string
	fail map[string]error
	ran  []string
}

func (f *fakeRunner) LookPath(name string) (string, error) {
	if slices.Contains(f.path, name) {
		return name, nil
	}
	return "", errors.New("not found")
}

func (f *fakeRunner) Exists(string) bool { return false }

func (f *fakeRunner) Output(_ context.Context, name string, args ...string) ([]byte, error) {
	k := strings.Join(append([]string{name}, args...), " ")
	if o, ok := f.out[k]; ok {
		return []byte(o), nil
	}
	if err, ok := f.fail[k]; ok {
		return nil, err
	}
	return nil, exec.ErrNotFound
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.ran = append(f.ran, strings.Join(append([]string{name}, args...), " "))
	return nil, nil
}

func TestProbeBrew(t *testing.T) {
	f := &fakeRunner{path: []string{"/opt/homebrew/bin/brew"}, out: map[string]string{
		"/opt/homebrew/bin/brew list --versions omlx": "omlx 0.8.4\n",
		"/opt/homebrew/bin/brew services info omlx --json": `[{"name":"omlx","service_name":"sh.brew.omlx","running":true,"loaded":true,"pid":13186,
			"file":"/Users/u/Library/LaunchAgents/sh.brew.omlx.plist","command":"/opt/homebrew/opt/omlx/bin/omlx serve","log_path":"/opt/homebrew/var/log/omlx.log"}]`,
		"lsof -nP -iTCP:8000 -sTCP:LISTEN -F pc": "p13186\ncPython\n",
	}}
	s := Probe(context.Background(), f, 8000)
	a := s.Active()
	if a == nil || a.Kind != "brew" || a.Label != "sh.brew.omlx" || !a.Running || a.PID != 13186 || a.LogPath != "/opt/homebrew/var/log/omlx.log" {
		t.Fatalf("active %+v", a)
	}
	if s.Version != "omlx 0.8.4" || s.PortOwner != "Python" || s.PortPID != 13186 || s.ForeignPort() || s.Agent.Installed {
		t.Errorf("service %+v", s)
	}
	got := Commands(a, "restart", s.BrewPath, GUIDomain())
	if len(got) != 1 || strings.Join(got[0], " ") != "/opt/homebrew/bin/brew services restart omlx" {
		t.Errorf("restart = %q", got)
	}
}

// launchctl, lsof and brew list all exit non-zero for "there is none". That
// is an answer; a tool that was cut off, could not run or reported an error of
// its own is not, and what it would have said must not be guessed.
func TestProbeTellsNoFromNoAnswer(t *testing.T) {
	exit := func(script string) error {
		_, err := exec.Command("sh", "-c", script).Output()
		return err
	}
	const (
		brew   = "/opt/homebrew/bin/brew"
		list   = brew + " list --versions omlx"
		info   = brew + " services info omlx --json"
		lsof   = "lsof -nP -iTCP:8000 -sTCP:LISTEN -F pc"
		loaded = `[{"name":"omlx","service_name":"sh.brew.omlx","running":true,"loaded":true,"pid":13186}]`
	)
	agent := "launchctl print " + GUIDomain() + "/" + agentLabel
	for _, c := range []struct {
		name   string
		change func(f *fakeRunner)
		unread bool
	}{
		{"everything answers", func(*fakeRunner) {}, false},
		{"nothing is there", func(f *fakeRunner) {
			delete(f.out, list)
			delete(f.out, lsof)
			f.fail = map[string]error{list: exit("exit 1"), lsof: exit("exit 1"), agent: exit("echo 'Could not find service' >&2; exit 113")}
		}, false},
		{"launchctl is cut off", func(f *fakeRunner) { f.fail[agent] = exit("kill -9 $$") }, true},
		{"lsof times out", func(f *fakeRunner) { delete(f.out, lsof); f.fail[lsof] = context.DeadlineExceeded }, true},
		{"brew list fails", func(f *fakeRunner) {
			delete(f.out, list)
			f.fail[list] = exit("echo 'Error: no space left' >&2; exit 1")
		}, true},
		{"brew services fails", func(f *fakeRunner) { delete(f.out, info); f.fail[info] = exit("exit 1") }, true},
		{"brew services says nonsense", func(f *fakeRunner) { f.out[info] = "==> Tapping homebrew/services" }, true},
	} {
		f := &fakeRunner{path: []string{brew}, fail: map[string]error{agent: exit("exit 113")},
			out: map[string]string{list: "omlx 0.8.4\n", info: loaded, lsof: "p13186\ncPython\n"}}
		c.change(f)
		if s := Probe(context.Background(), f, 8000); s.Unread != c.unread {
			t.Errorf("%s: Unread = %v, want %v (%+v)", c.name, s.Unread, c.unread, s)
		}
	}
}

func TestRunCommandsQuotesFailure(t *testing.T) {
	f := &failRunner{}
	err := RunCommands(context.Background(), f, [][]string{{"launchctl", "bootstrap", "gui/1", "/x.plist"}, {"never"}})
	if err == nil || !strings.Contains(err.Error(), "launchctl bootstrap") || !strings.Contains(err.Error(), "already loaded") || f.calls != 1 {
		t.Errorf("err %v calls %d", err, f.calls)
	}
}

type failRunner struct{ calls int }

func (f *failRunner) LookPath(string) (string, error) { return "", errors.New("not found") }
func (f *failRunner) Exists(string) bool              { return false }

func (f *failRunner) Output(context.Context, string, ...string) ([]byte, error) { return nil, nil }
func (f *failRunner) Run(context.Context, string, ...string) ([]byte, error) {
	f.calls++
	return []byte("Bootstrap failed: 5: already loaded\n"), errors.New("exit status 5")
}

func TestIsLocalURL(t *testing.T) {
	for raw, want := range map[string]bool{
		"http://127.0.0.1:8000": true, "http://localhost:8000/v1": true, "http://[::1]:8000": true, "http://omlx.localhost": true,
		"http://192.168.1.20:8000": false, "https://api.openai.com/v1": false, "http://studio.local:8000": false, "::bad": false,
	} {
		if got := IsLocalURL(raw); got != want {
			t.Errorf("IsLocalURL(%q) = %v, want %v", raw, got, want)
		}
	}
}
