package monitor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"gateway42/internal/engine"
	"gateway42/internal/host"
	"gateway42/internal/omlx"
)

// fakeOMLXServer answers the routes omlx.Snapshot reads. reject makes every
// route but /health answer 401, as oMLX does for a wrong key.
func fakeOMLXServer(t *testing.T, reject bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.Write([]byte(`{"status":"healthy"}`))
			return
		}
		if reject {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body := map[string]string{
			"/api/status": `{"version":"0.7.3","total_requests":7,"active_requests":1,"waiting_requests":2,
				"model_memory_used":3000,"model_memory_max":10000}`,
			"/admin/api/activity": `{"active_models":{"models":[],"memory_pressure":{"enabled":true,"pressure_level":"soft"}}}`,
			"/v1/models/status":   `{"models":[{"id":"m","loaded":true,"resident_estimated_size":3000}]}`,
			"/v1/models":          `{"data":[{"id":"m"}]}`,
		}[r.URL.Path]
		if body == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func registryWith(cfgs ...engine.Config) *engine.Registry {
	reg := engine.New(engine.Options{Concurrency: 2})
	adapters := map[int]engine.Engine{}
	for _, c := range cfgs {
		adapters[c.ID] = engine.NewAdapter(c, 2)
	}
	reg.SetEngines(cfgs, adapters)
	return reg
}

func TestReadEngineMapsOverviewStates(t *testing.T) {
	ctx := context.Background()
	unknownNumbers := func(r EngineReading) bool {
		return r.Active == -1 && r.Waiting == -1 && r.TotalRequests == -1 && r.MemUsed == -1 && r.MemCeiling == -1 && r.Models == -1 && r.Pressure == ""
	}

	srv := fakeOMLXServer(t, false)
	cfg := engine.Config{ID: 1, Name: "oMLX", Type: engine.TypeOMLX, BaseURL: srv.URL}
	reg := registryWith(cfg)
	src := NewSources(reg, omlx.NewCache(2*time.Second), &nullRunner{}, nil)
	got := src.ReadEngine(ctx, cfg)
	want := EngineReading{State: "running", Active: 1, Waiting: 2, TotalRequests: 7, MemUsed: 3000, MemCeiling: 10000, Pressure: "soft", Models: 1}
	if got != want {
		t.Errorf("running reading = %+v, want %+v", got, want)
	}
	if probes, _ := reg.ProbeSnapshot(); len(probes) == 0 {
		t.Error("the reading did not refresh the registry's probe cache")
	}

	rejecting := fakeOMLXServer(t, true)
	cfg2 := engine.Config{ID: 2, Name: "oMLX", Type: engine.TypeOMLX, BaseURL: rejecting.URL}
	src = NewSources(registryWith(cfg2), omlx.NewCache(2*time.Second), &nullRunner{}, nil)
	if got := src.ReadEngine(ctx, cfg2); got.State != "auth" || !unknownNumbers(got) {
		t.Errorf("rejected key reading = %+v, want auth with every number unknown", got)
	}

	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	cfg3 := engine.Config{ID: 3, Name: "oMLX", Type: engine.TypeOMLX, BaseURL: closed.URL}
	src = NewSources(registryWith(cfg3), omlx.NewCache(2*time.Second), &nullRunner{}, nil)
	if got := src.ReadEngine(ctx, cfg3); got.State != "down" || !unknownNumbers(got) {
		t.Errorf("closed port reading = %+v, want down with every number unknown", got)
	}

	// An engine the registry has no adapter for cannot be read.
	src = NewSources(engine.New(engine.Options{}), omlx.NewCache(2*time.Second), &nullRunner{}, nil)
	if got := src.ReadEngine(ctx, cfg); got.State != "" || !unknownNumbers(got) {
		t.Errorf("engine without an adapter = %+v, want unknown", got)
	}
}

// nullRunner is a Mac with nothing installed; it records what was asked.
type nullRunner struct {
	mu    sync.Mutex
	calls int
}

func (n *nullRunner) note() {
	n.mu.Lock()
	n.calls++
	n.mu.Unlock()
}
func (n *nullRunner) LookPath(string) (string, error) { n.note(); return "", errors.New("not found") }
func (n *nullRunner) Exists(string) bool              { n.note(); return false }
func (n *nullRunner) Output(context.Context, string, ...string) ([]byte, error) {
	n.note()
	return nil, errors.New("not found")
}
func (n *nullRunner) Run(context.Context, string, ...string) ([]byte, error) {
	n.note()
	return nil, errors.New("not found")
}

func TestProbeSupervisorOnlyForLocalOMLX(t *testing.T) {
	ctx := context.Background()
	r := &nullRunner{}
	src := NewSources(engine.New(engine.Options{}), omlx.NewCache(time.Second), r, nil)
	remote := engine.Config{ID: 1, Name: "far", Type: engine.TypeOMLX, BaseURL: "http://10.0.0.5:8000/v1"}
	if got := src.ProbeSupervisor(ctx, remote); got != nil {
		t.Errorf("remote oMLX probed: %+v", got)
	}
	compat := engine.Config{ID: 2, Name: "mfluxible", Type: engine.TypeOpenAICompat, BaseURL: "http://127.0.0.1:8420/v1"}
	if got := src.ProbeSupervisor(ctx, compat); got != nil {
		t.Errorf("local openai_compat probed: %+v", got)
	}
	if r.calls != 0 {
		t.Errorf("the runner was used %d times for engines that are not local oMLX", r.calls)
	}
	local := engine.Config{ID: 3, Name: "oMLX", Type: engine.TypeOMLX, BaseURL: "http://127.0.0.1:8000/v1"}
	if got := src.ProbeSupervisor(ctx, local); got == nil || r.calls == 0 {
		t.Errorf("local oMLX: service %+v after %d runner calls; want a probe", got, r.calls)
	}
}

var _ host.Runner = (*nullRunner)(nil)

// askRunner is a Mac with nothing installed that records what launchctl was
// asked about.
type askRunner struct {
	nullRunner
	asked []string
}

func (a *askRunner) Output(_ context.Context, name string, args ...string) ([]byte, error) {
	a.mu.Lock()
	a.asked = append(a.asked, strings.Join(append([]string{name}, args...), " "))
	a.mu.Unlock()
	return nil, errors.New("not found")
}

func TestProbeSupervisorUsesTheKind(t *testing.T) {
	r := &askRunner{}
	src := NewSources(engine.New(engine.Options{}), omlx.NewCache(time.Second), r, nil)
	c := engine.Config{ID: 3, Name: "mfluxible", Type: engine.TypeMfluxible, BaseURL: "http://127.0.0.1:8420/v1"}
	if got := src.ProbeSupervisor(context.Background(), c); got == nil || got.Agent.Label != "nl.org42.mfluxible" {
		t.Fatalf("probe = %+v, want the mfluxible agent", got)
	}
	joined := strings.Join(r.asked, "\n")
	if !strings.Contains(joined, "/nl.org42.mfluxible") || !strings.Contains(joined, "/com.mfluxible.serve") ||
		strings.Contains(joined, "omlx") {
		t.Errorf("asked:\n%s", joined)
	}
}

func TestImageReading(t *testing.T) {
	health := `{"status":"ok","version":"0.9.3","model_loaded":%s,"available":["flux2-klein-4b"],
		"model":{"name":"flux2-klein-4b","label":"FLUX.2-klein-4B","quantize":4},
		"memory":{"active_bytes":4600000000,"cache_bytes":300000000,"peak_bytes":9100000000}}`
	for _, c := range []struct {
		loaded string
		want   EngineReading
	}{
		{"true", EngineReading{State: "running", Active: -1, Waiting: -1, TotalRequests: -1, MemUsed: 4900000000, MemCeiling: -1, Models: 1, ImageModel: "FLUX.2-klein-4B"}},
		{"false", EngineReading{State: "running", Active: -1, Waiting: -1, TotalRequests: -1, MemUsed: 4900000000, MemCeiling: -1, Models: 0, ImageModel: "FLUX.2-klein-4B"}},
	} {
		body := fmt.Sprintf(health, c.loaded)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/health" {
				w.Write([]byte(body))
				return
			}
			w.WriteHeader(404)
		}))
		cfg := engine.Config{ID: 3, Name: "mfluxible", Type: engine.TypeMfluxible, BaseURL: srv.URL + "/v1"}
		src := NewSources(registryWith(cfg), omlx.NewCache(2*time.Second), &nullRunner{}, nil)
		if got := src.ReadEngine(context.Background(), cfg); got != c.want {
			t.Errorf("model_loaded %s: reading = %+v, want %+v", c.loaded, got, c.want)
		}
		srv.Close()
	}
}
