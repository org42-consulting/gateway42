package web

import (
	"context"
	"gateway42/internal/host"
	"gateway42/internal/omlx"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	brewStays  = "It stays down, also after the Mac restarts, until someone starts it here."
	agentStays = "It stays down until someone starts it here. After a restart of the Mac, launchd may start it again."
	comesBack  = "It starts again by itself."
	noAnswer   = "oMLX does not answer, so what it is doing now is not known."
)

func TestStopCost(t *testing.T) {
	brew, agent := &host.Supervisor{Kind: "brew"}, &host.Supervisor{Kind: "launchd"}
	m := func(id string, size int64) omlx.LoadedModel { return omlx.LoadedModel{ID: id, ResidentBytes: size} }
	for name, c := range map[string]struct {
		o    omlx.Overview
		sup  *host.Supervisor
		verb string
		want []string
	}{
		"idle": {omlx.Overview{RatesKnown: true}, brew, "stop",
			[]string{"No request is running.", "No model is in memory.", brewStays}},
		"one of each": {omlx.Overview{RatesKnown: true, Active: 1, Waiting: 1, LoadSecPerGiB: 2, Models: []omlx.LoadedModel{m("a", 20<<30)}}, agent, "stop",
			[]string{"1 request is running and 1 is waiting. They fail.", "1 model leaves memory: a (21.5 GB). Loading it again takes about 40 s.", agentStays}},
		"one request": {omlx.Overview{RatesKnown: true, Active: 1}, brew, "restart",
			[]string{"1 request is running. It fails.", "No model is in memory.", comesBack}},
		"several": {omlx.Overview{RatesKnown: true, Active: 2, Waiting: 1, LoadSecPerGiB: 2, Models: []omlx.LoadedModel{m("a", 16<<30), m("b", 4<<30)}}, brew, "stop",
			[]string{"2 requests are running and 1 is waiting. They fail.", "2 models leave memory: a (17.2 GB) and b (4.3 GB). Loading them again takes about 40 s.", brewStays}},
		"only waiting": {omlx.Overview{RatesKnown: true, Waiting: 3}, brew, "stop",
			[]string{"3 requests are waiting. They fail.", "No model is in memory.", brewStays}},
		"no estimate": {omlx.Overview{RatesKnown: true, Models: []omlx.LoadedModel{m("a", 4<<30), m("b", 0)}}, brew, "restart",
			[]string{"No request is running.", "2 models leave memory: a (4.3 GB) and b.", comesBack}},
		"four models": {omlx.Overview{RatesKnown: true, Models: []omlx.LoadedModel{m("a", 1e9), m("b", 1e9), m("c", 1e9), m("d", 1e9)}}, brew, "restart",
			[]string{"No request is running.", "4 models leave memory: a (1.0 GB), b (1.0 GB), c (1.0 GB) and d (1.0 GB).", comesBack}},
		"many models": {omlx.Overview{RatesKnown: true, Models: []omlx.LoadedModel{m("a", 1e9), m("b", 1e9), m("c", 1e9), m("d", 1e9), m("e", 1e9), m("f", 1e9), m("g", 1e9)}}, brew, "restart",
			[]string{"No request is running.", "7 models leave memory: a (1.0 GB), b (1.0 GB), c (1.0 GB) and 4 more.", comesBack}},
		"parts unread": {omlx.Overview{Errors: map[string]string{"status": "timed out", "models": "timed out"}}, brew, "restart",
			[]string{"Whether a request is running is not known.", "Which models are in memory is not known.", comesBack}},
		"key rejected": {omlx.Overview{State: omlx.StateAuth}, brew, "stop",
			[]string{"oMLX rejects gateway42's API key, so what it is doing now is not known.", brewStays}},
	} {
		t.Run(name, func(t *testing.T) {
			c.o.FetchedAt = time.Now()
			if c.o.State == "" {
				c.o.State = omlx.StateRunning
			}
			if got := stopCost(c.o, c.sup, c.verb); strings.Join(got, "\n") != strings.Join(c.want, "\n") {
				t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
		})
	}
}

// The last figures of an oMLX that hangs are not what it is doing now.
func TestStopCostWhenNotAnswering(t *testing.T) {
	old := omlx.Overview{RatesKnown: true, Active: 4, Models: []omlx.LoadedModel{{ID: "a", ResidentBytes: 1e9}}}
	stale, slow := old, old
	stale.State, stale.Stale, stale.FetchedAt = omlx.StateDown, true, time.Now()
	slow.State, slow.FetchedAt = omlx.StateRunning, time.Now().Add(-time.Minute) // Cache.Get's grace: an old answer
	for name, o := range map[string]omlx.Overview{"stale": stale, "slow": slow} {
		if got := strings.Join(stopCost(o, &host.Supervisor{Kind: "brew"}, "stop"), "\n"); got != noAnswer+"\n"+brewStays {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestHeaderCarriesTheCost(t *testing.T) {
	_, r := serviceSetup(t, newLiveOMLX(t).URL, &svcRunner{}, "")
	body := serve(r, adminGet(t, "/admin/engines/1/header")).Body.String()
	for verb, want := range map[string]string{"stop": brewStays, "restart": comesBack} {
		block := between(body, `<div hidden data-cost="`+verb+`">`, "</div>")
		if !strings.Contains(block, "<p>"+want+"</p>") || !strings.Contains(block, "<p>2 requests are running. They fail.</p>") {
			t.Errorf("%s cost = %s", verb, block)
		}
		if tag := svcButton(t, body, verb); strings.Contains(tag, "disabled") || !strings.Contains(tag, "data-ask") {
			t.Errorf("%s button does not ask first: %s", verb, tag)
		}
	}
	if tag := svcButton(t, body, "start"); strings.Contains(tag, "data-ask") {
		t.Errorf("Start asks first: %s", tag)
	}
}

// bareMac has neither Homebrew's oMLX nor the agent.
type bareMac struct{ svcRunner }

func (*bareMac) LookPath(string) (string, error) { return "", exec.ErrNotFound }
func (*bareMac) Output(context.Context, string, ...string) ([]byte, error) {
	return nil, exec.ErrNotFound
}

func TestServiceStatusWithoutSupervisor(t *testing.T) {
	var up atomic.Bool
	up.Store(true)
	ws, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, "")
	ws.runner = &bareMac{}
	got := plain(serve(r, adminGet(t, "/admin/engines/1/service")).Body.String())
	if want := "gateway42 can start and stop oMLX when Homebrew installed it. If oMLX.app runs it, use the app's own menu."; !strings.Contains(got, want) {
		t.Errorf("status = %s", got)
	}
}

// agentMac runs oMLX as the com.omlx.serve agent. bootout only asks launchd to
// stop it: launchctl print goes on finding it for lag more calls.
type agentMac struct {
	mu     sync.Mutex
	lag    int
	booted bool
	prints int // since bootout
	down   func()
}

func (*agentMac) LookPath(string) (string, error) { return "", exec.ErrNotFound }
func (*agentMac) Exists(string) bool              { return true }

func (m *agentMac) Output(_ context.Context, name string, args ...string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if name != "launchctl" {
		return nil, exec.ErrNotFound
	}
	if m.booted {
		if m.prints++; m.prints > m.lag {
			return exec.Command("sh", "-c", "exit 113").Output()
		}
	}
	return []byte("gui/501/com.omlx.serve = {\n\tstate = running\n\tpid = 77\n}\n"), nil
}

func (m *agentMac) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if args[0] == "bootout" {
		m.booted = true
		m.down()
	}
	return nil, nil
}

func TestAgentStopWaitsForLaunchd(t *testing.T) {
	for name, c := range map[string]struct {
		lag  int
		want string
	}{
		"gone after three":  {3, "oMLX stopped. It stays down until it is started again."},
		"still there after": {1 << 30, "oMLX stopped, but launchd has not finished. Wait a minute before starting it again."},
	} {
		t.Run(name, func(t *testing.T) {
			var up atomic.Bool
			up.Store(true)
			ws, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, "")
			mac := &agentMac{lag: c.lag, down: func() { up.Store(false) }}
			ws.runner, ws.svcWait, ws.svcTick = mac, 300*time.Millisecond, 10*time.Millisecond
			rec := serve(r, adminPost(t, "/admin/engines/1/service/stop", nil))
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), c.want) {
				t.Errorf("stop: %d %s", rec.Code, rec.Body)
			}
			if c.lag == 3 && mac.prints != 4 {
				t.Errorf("launchctl asked %d times after the bootout, want 4", mac.prints)
			}
		})
	}
}
