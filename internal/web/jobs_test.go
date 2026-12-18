package web

import (
	"context"
	"encoding/json"
	"fmt"
	"gateway42/internal/engine"
	"gateway42/internal/host"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// jobOf is engine id's job as it stands, copied under the lock.
func jobOf(ws *Server, id int) (serviceJob, bool) {
	ws.svc.mu.Lock()
	defer ws.svc.mu.Unlock()
	j := ws.svc.jobs[id]
	if j == nil {
		return serviceJob{}, false
	}
	return *j, true
}

func TestLongStartBecomesAJob(t *testing.T) {
	mac := newMfluxMac(1)
	mac.loaded, mac.upAfter = false, 300*time.Millisecond
	mac.up.Store(false)
	ws, r, _ := mfluxSetup(t, mac)
	ws.svcWait, ws.longWait = 50*time.Millisecond, 2*time.Second
	rec := serve(r, adminPost(t, "/admin/engines/3/service/start", nil))
	var res actionResult
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if rec.Code != http.StatusOK || !res.OK || !strings.HasPrefix(res.Message,
		"mfluxible is starting. A first start downloads and prepares the image model, which can take up to 2s. This page says when it answers.") {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		j, ok := jobOf(ws, 3)
		if ok && j.State == "done" {
			if !strings.HasPrefix(j.Message, "mfluxible is answering (") {
				t.Errorf("done message %q", j.Message)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job = %+v after 3 s, want done", j)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if c := mac.commands(); len(c) != 1 || !strings.HasPrefix(c[0], "launchctl bootstrap ") {
		t.Errorf("ran %q", c)
	}
}

// crashMac is mfluxible exiting with code 1 at once, launchd starting it
// again: runs goes from 1 to 2 by the third look.
type crashMac struct {
	mu     sync.Mutex
	prints int
}

func (*crashMac) LookPath(string) (string, error) { return "", exec.ErrNotFound }
func (*crashMac) Exists(p string) bool            { return strings.HasSuffix(p, "/nl.org42.mfluxible.plist") }
func (*crashMac) Run(context.Context, string, ...string) ([]byte, error) {
	return nil, nil
}
func (c *crashMac) Output(_ context.Context, name string, args ...string) ([]byte, error) {
	if name == "launchctl" && len(args) == 2 && args[0] == "print" && strings.HasSuffix(args[1], "/nl.org42.mfluxible") {
		c.mu.Lock()
		c.prints++
		runs := 1
		if c.prints > 2 {
			runs = 2
		}
		c.mu.Unlock()
		return []byte(fmt.Sprintf("gui/501/nl.org42.mfluxible = {\n\tstate = running\n\tpid = 502\n\truns = %d\n\tlast exit code = 1\n}\n", runs)), nil
	}
	return exec.Command("sh", "-c", "exit 113").Output()
}

// neverUp is a stopped fake mfluxible's adapter.
func neverUp(t *testing.T) *engine.OpenAICompatAdapter {
	var up atomic.Bool
	srv := fakeMflux(t, &up)
	ec := engine.Config{ID: 3, Name: "mfluxible", Type: engine.TypeMfluxible, BaseURL: srv.URL + "/v1"}
	return engine.NewAdapter(ec, 2)
}

func TestStartJobFailsWhenTheProcessExits(t *testing.T) {
	ws, _, _ := mfluxSetup(t, newMfluxMac(1))
	ws.runner, ws.longWait = &crashMac{}, 2*time.Second
	job := &serviceJob{Verb: "start", Since: time.Now(), State: "running"}
	sup := host.Supervisor{Kind: "launchd", Label: "nl.org42.mfluxible", Loaded: true, Running: true, Runs: 1, LastExit: -1}
	ws.startJob(3, neverUp(t), host.MfluxibleService, sup, job)
	if job.State != "failed" || job.Message != "mfluxible stopped while starting (exit code 1). Its log below says why." {
		t.Errorf("job = %+v", job)
	}
}

func TestStartJobGivesUp(t *testing.T) {
	mac := newMfluxMac(1) // the agent runs on, /health never answers
	ws, _, _ := mfluxSetup(t, mac)
	ws.longWait = 200 * time.Millisecond
	job := &serviceJob{Verb: "start", Since: time.Now(), State: "running"}
	sup := host.Supervisor{Kind: "launchd", Label: "nl.org42.mfluxible", Loaded: true, Running: true, Runs: 1, LastExit: 0}
	start := time.Now()
	ws.startJob(3, neverUp(t), host.MfluxibleService, sup, job)
	if job.State != "failed" || job.Message != "mfluxible did not answer within 200ms. Its log below says why." {
		t.Errorf("job = %+v", job)
	}
	if took := time.Since(start); took < 200*time.Millisecond || took > 2*time.Second {
		t.Errorf("gave up after %s", took)
	}
}

func TestOtherActionsWaitForTheJob(t *testing.T) {
	mac := newMfluxMac(1)
	ws, r, _ := mfluxSetup(t, mac)
	var up atomic.Bool
	up.Store(true)
	other := fakeMflux(t, &up)
	cfgs := []engine.Config{
		{ID: 3, Name: "mfluxible", Type: engine.TypeMfluxible, BaseURL: ws.engineAdapter(3).Config().BaseURL},
		{ID: 4, Name: "second", Type: engine.TypeMfluxible, BaseURL: other.URL + "/v1"},
	}
	useEngines(t, cfgs, map[int]engine.Engine{3: engine.NewAdapter(cfgs[0], 2), 4: engine.NewAdapter(cfgs[1], 2)})
	ws.svc.mu.Lock()
	ws.svc.jobs[3] = &serviceJob{Verb: "start", Since: time.Now(), State: "running"}
	ws.svc.mu.Unlock()
	rec := serve(r, adminPost(t, "/admin/engines/3/service/stop", nil))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "mfluxible is still starting") {
		t.Errorf("engine 3: %d %s", rec.Code, rec.Body)
	}
	if len(mac.commands()) != 0 {
		t.Errorf("ran %q while the job runs", mac.commands())
	}
	if rec := serve(r, adminPost(t, "/admin/engines/4/service/restart", nil)); rec.Code == http.StatusConflict {
		t.Errorf("engine 4 waits for engine 3's job: %s", rec.Body)
	}
}

// While a start or a switch runs and mfluxible does not answer yet, the
// header's chip and the engine list say so, as the dashboard does, instead
// of "Not answering".
func TestStartingChip(t *testing.T) {
	ws, r, up := mfluxSetup(t, newMfluxMac(1))
	up.Store(false)
	for _, c := range []struct {
		job        serviceJob
		chip, item string
	}{
		{serviceJob{Verb: "start", Since: time.Now(), State: "running"}, `<span class="eh-chip eh-starting">`, `data-state="starting">Starting…</span>`},
		{serviceJob{Verb: "restart", Model: "flux2-klein-9b", Since: time.Now(), State: "running"}, `Switching</span>`, `data-state="starting">Starting…</span>`},
		{serviceJob{Verb: "start", Since: time.Now(), State: "failed", Message: "x", Ended: time.Now()}, `Not answering</span>`, `data-state="offline">Not answering</span>`},
	} {
		j := c.job
		ws.svc.mu.Lock()
		ws.svc.jobs[3] = &j
		ws.svc.mu.Unlock()
		head := serve(r, adminGet(t, "/admin/engines/3/header")).Body.String()
		if !strings.Contains(head, c.chip) || !strings.Contains(head, c.item) {
			t.Errorf("job %s %s: want %q and %q in\n%s", j.Verb, j.State, c.chip, c.item, head)
		}
		if j.State == "running" && strings.Contains(head, "Not answering") {
			t.Errorf("job %s running: the header still says Not answering:\n%s", j.Verb, head)
		}
		// The Models tab follows the job by this mark: Switch waits, and the
		// list reloads once the job ends.
		if marked := strings.Contains(head, `data-job="running"`); marked != (j.State == "running") {
			t.Errorf("job %s %s: running mark = %v", j.Verb, j.State, marked)
		}
	}
}

func TestStartingHeader(t *testing.T) {
	ws, r, up := mfluxSetup(t, newMfluxMac(1))
	up.Store(false)
	since := time.Date(2027, 1, 15, 10, 2, 0, 0, time.Local)
	ws.svc.mu.Lock()
	ws.svc.jobs[3] = &serviceJob{Verb: "start", Since: since, State: "running"}
	ws.svc.mu.Unlock()
	head := serve(r, adminGet(t, "/admin/engines/3/header")).Body.String()
	if !strings.Contains(head, "Starting… since 10:02") || !strings.Contains(head, `aria-label="Stop" title="Stop mfluxible" disabled`) {
		t.Errorf("header while starting:\n%s", head)
	}
	failed := "mfluxible stopped while starting (exit code 1). Its log below says why."
	ws.svc.mu.Lock()
	ws.svc.jobs[3].State, ws.svc.jobs[3].Message, ws.svc.jobs[3].Ended = "failed", failed, time.Now()
	ws.svc.mu.Unlock()
	if head := serve(r, adminGet(t, "/admin/engines/3/header")).Body.String(); !strings.Contains(head, failed) {
		t.Errorf("header after the job lacks its message:\n%s", head)
	}
	ws.svc.mu.Lock()
	ws.svc.jobs[3].Ended = time.Now().Add(-2 * time.Minute)
	ws.svc.mu.Unlock()
	if head := serve(r, adminGet(t, "/admin/engines/3/header")).Body.String(); strings.Contains(head, failed) {
		t.Errorf("the message shows two minutes on:\n%s", head)
	}
	if _, ok := jobOf(ws, 3); ok {
		t.Error("an old job is kept")
	}
}
