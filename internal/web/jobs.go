package web

import (
	"context"
	"fmt"
	"gateway42/internal/engine"
	"gateway42/internal/host"
	"log/slog"
	"time"
)

// Long starts. A first mfluxible start downloads and quantizes its model,
// which can take half an hour: far past what a request should wait. When a
// kind's StartWait is longer than the action's own wait and the engine has
// not answered by then, the action answers at once and a job watches the
// start in the background; the header and the dashboard say how it goes.

// serviceJob is a service action that outlives its request.
type serviceJob struct {
	Verb, Model, Previous string // Model and Previous: a model switch (Task 8)
	Since                 time.Time
	State                 string // "running", "done" or "failed"
	Message               string
	Ended                 time.Time // when State left "running"
}

// jobShown is how long the header shows how a job ended.
const jobShown = time.Minute

// startWait is how long a start of spec's kind may take: ws.longWait when
// set (tests), else the spec's.
func (ws *Server) startWait(spec host.ServiceSpec) time.Duration {
	if ws.longWait > 0 {
		return ws.longWait
	}
	return spec.StartWait
}

// handOver turns a start that has not answered yet into a job. It runs while
// the action still holds the host-wide busy flag, so no other action comes
// between; the job then holds only its engine.
func (ws *Server) handOver(id int, a *engine.OpenAICompatAdapter, spec host.ServiceSpec, sup host.Supervisor, verb string, since time.Time) {
	if sup.Kind == "launchd" {
		// How often launchd has run it after the command: a later rise is
		// the process ending and launchd starting it again.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if now, ok := host.ReadAgent(ctx, ws.runner, sup.Label); ok && now.Loaded {
			sup = now
		}
		cancel()
	}
	job := &serviceJob{Verb: verb, Since: since, State: "running"}
	ws.svc.mu.Lock()
	ws.svc.jobs[id] = job
	ws.svc.mu.Unlock()
	if ws.monitor != nil {
		ws.monitor.RecordStarting(id, since, since.Add(ws.startWait(spec)))
	}
	slog.Info("engine start continues in the background", "engine", id, "kind", spec.Name, "action", verb)
	go ws.startJob(id, a, spec, sup, job)
}

// startJob watches a start or restart in the background until the engine
// answers, its process exits, or spec.StartWait passes.
func (ws *Server) startJob(id int, a *engine.OpenAICompatAdapter, spec host.ServiceSpec, sup host.Supervisor, job *serviceJob) {
	wait := ws.startWait(spec)
	ctx, cancel := context.WithTimeout(context.Background(), wait+time.Minute)
	defer cancel()
	deadline := job.Since.Add(wait)
	runs := sup.Runs
	state, msg := "failed", fmt.Sprintf("%s did not answer within %s. Its log below says why.", spec.Name, waitWords(wait))
watch:
	for {
		if omlxUp(ctx, a) {
			state, msg = "done", fmt.Sprintf("%s is answering (%s after the %s)", spec.Name, time.Since(job.Since).Round(time.Second), job.Verb)
			break
		}
		if sup.Kind == "launchd" {
			if now, ok := host.ReadAgent(ctx, ws.runner, sup.Label); ok && exited(now, &runs) {
				msg = spec.Name + " stopped while starting. Its log below says why."
				if now.LastExit > 0 {
					msg = fmt.Sprintf("%s stopped while starting (exit code %d). Its log below says why.", spec.Name, now.LastExit)
				}
				break
			}
		}
		if !time.Now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			break watch
		case <-time.After(ws.svcTick):
		}
	}

	ws.svc.mu.Lock()
	job.State, job.Message, job.Ended = state, msg, time.Now()
	ws.svc.mu.Unlock()
	slog.Info("engine start job ended", "engine", id, "kind", spec.Name, "state", state, "message", msg)
	ws.omlx.Invalidate(id)
	if ws.monitor != nil {
		ws.monitor.ClearStarting(id)
		rctx, rcancel := context.WithTimeout(context.Background(), 30*time.Second)
		ws.monitor.Refresh(rctx)
		rcancel()
	}
}

// exited reports whether the agent's process ended while the job watched:
// launchd ran it again (its runs rose past what the job saw first), or it is
// down after a failure.
func exited(a host.Supervisor, runs *int) bool {
	switch {
	case *runs < 0:
		*runs = a.Runs // the first count to compare with
	case a.Runs > *runs:
		return true
	}
	return a.Loaded && !a.Running && a.LastExit > 0
}

// waitWords is a wait as the copy says it: "30 minutes", "1 minute", else Go's
// own ("200ms").
func waitWords(d time.Duration) string {
	switch {
	case d == time.Minute:
		return "1 minute"
	case d > time.Minute && d%time.Minute == 0:
		return fmt.Sprintf("%d minutes", d/time.Minute)
	}
	return d.String()
}
