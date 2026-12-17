package omlx

import (
	"gateway42/internal/engine"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const testKey = "sk-omlx-main"

// Payload shapes recorded from oMLX 0.7.3 (trimmed to the fields used).
const (
	statusJSON = `{"status":"ok","version":"0.7.3","uptime_seconds":273600,"models_loaded":2,
		"total_requests":1234,"active_requests":2,"waiting_requests":1,"cache_efficiency":63.0,
		"avg_prefill_tps":820.5,"avg_generation_tps":41.2,
		"model_memory_used":27000000000,"model_memory_max":50000000000}`
	activityJSON = `{"active_models":{"models":[
		{"id":"qwen3-32b-4bit","active_requests":2,"waiting_requests":1,"idle_seconds":0,
		 "prefilling":[{"id":"r1"}],"generating":[{"id":"r2"}]},
		{"id":"gemma-3-12b","active_requests":0,"waiting_requests":0,"idle_seconds":240,"prefilling":[],"generating":[]}],
		"model_memory_used":25500000000,"model_memory_max":50000000000,
		"memory_pressure":{"enabled":true,"current_bytes":25500000000,"soft_bytes":40000000000,"hard_bytes":48000000000,"pressure_level":"normal"},
		"total_active_requests":2,"total_waiting_requests":1}}`
	modelsStatusJSON = `{"final_ceiling":54000000000,"current_model_memory":25500000000,"model_count":3,"loaded_count":2,
		"models":[
		{"id":"gemma-3-12b","loaded":true,"is_loading":false,"resident_estimated_size":7400000000,"pinned":false},
		{"id":"qwen3-32b-4bit","loaded":true,"is_loading":false,"resident_estimated_size":18100000000,"pinned":true},
		{"id":"llama-3-8b","loaded":false,"is_loading":false,"resident_estimated_size":4500000000}]}`
	deviceJSON = `{"chip_name":"Apple M3 Ultra","chip_variant":"Ultra","memory_gb":64,"gpu_cores":60}`
)

// fakeOMLX serves the oMLX routes Snapshot reads. override replaces one
// path's handler; every admin route requires the main key.
type fakeOMLX struct {
	srv      *httptest.Server
	mu       sync.Mutex
	hits     map[string]int
	override map[string]http.HandlerFunc
	all      http.HandlerFunc // when set, serves every request
}

func newFake(t *testing.T) *fakeOMLX {
	f := &fakeOMLX{hits: map[string]int{}, override: map[string]http.HandlerFunc{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOMLX) hit(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[path]
}

func (f *fakeOMLX) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.hits[r.URL.Path]++
	h := f.override[r.URL.Path]
	if f.all != nil {
		h = f.all
	}
	f.mu.Unlock()
	if h != nil {
		h(w, r)
		return
	}
	if r.URL.Path == "/health" {
		w.Write([]byte(`{"status":"healthy"}`))
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+testKey {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"detail":"Invalid API key"}`))
		return
	}
	body := map[string]string{
		"/api/status":            statusJSON,
		"/admin/api/activity":    activityJSON,
		"/v1/models/status":      modelsStatusJSON,
		"/admin/api/device-info": deviceJSON,
		"/v1/models":             `{"data":[]}`,
	}[r.URL.Path]
	if body == "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Write([]byte(body))
}

func adapter(f *fakeOMLX, key string) *engine.OpenAICompatAdapter {
	return engine.NewAdapter(engine.Config{ID: 1, Name: "studio", Type: engine.TypeOMLX, BaseURL: f.srv.URL, APIKey: key}, 2)
}

func TestSnapshotHappyPath(t *testing.T) {
	f := newFake(t)
	o := Snapshot(t.Context(), 1, "studio", adapter(f, testKey))
	if o.State != StateRunning || o.Version != "0.7.3" || o.EngineName != "studio" {
		t.Fatalf("headline = %q %q %q", o.State, o.Version, o.EngineName)
	}
	if o.CachePct != 63 {
		t.Errorf("CachePct = %v, want 63 (already a percent)", o.CachePct)
	}
	if o.Active != 2 || o.Waiting != 1 || o.GenTPS != 41.2 || o.PrefillTPS != 820.5 {
		t.Errorf("load = %d %d %v %v", o.Active, o.Waiting, o.GenTPS, o.PrefillTPS)
	}
	if o.MemCeiling != 54000000000 || o.MemUsed != 25500000000 {
		t.Errorf("mem = %d / %d", o.MemUsed, o.MemCeiling)
	}
	if !o.PressureEnabled || o.SoftBytes != 40000000000 || o.HardBytes != 48000000000 || o.PressureLevel != "normal" || o.Mem != MemOK {
		t.Errorf("pressure = %+v", o)
	}
	if len(o.Models) != 2 || o.Models[0].ID != "qwen3-32b-4bit" || o.Models[1].ID != "gemma-3-12b" {
		t.Fatalf("models = %+v (want loaded only, biggest first)", o.Models)
	}
	q := o.Models[0]
	if !q.Pinned || q.ResidentBytes != 18100000000 || q.Generating != 1 || q.Prefilling != 1 || q.Active != 2 || q.Waiting != 1 {
		t.Errorf("qwen = %+v", q)
	}
	if o.Models[1].IdleSeconds != 240 {
		t.Errorf("gemma idle = %v", o.Models[1].IdleSeconds)
	}
	if o.Device == nil || o.Device.ChipName != "Apple M3 Ultra" || o.Device.GPUCores != 60 {
		t.Errorf("device = %+v", o.Device)
	}
	if len(o.Checks) != 4 {
		t.Fatalf("checks = %+v", o.Checks)
	}
	for _, c := range o.Checks {
		if !c.OK {
			t.Errorf("check %s failed: %+v", c.Path, c)
		}
	}
	if len(o.Errors) != 0 {
		t.Errorf("errors = %v", o.Errors)
	}
}

func TestSnapshotCeilingFallback(t *testing.T) {
	f := newFake(t)
	f.override["/v1/models/status"] = func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"final_ceiling":0,"models":[]}`))
	}
	o := Snapshot(t.Context(), 1, "studio", adapter(f, testKey))
	if o.MemCeiling != 50000000000 {
		t.Errorf("MemCeiling = %d, want model_memory_max", o.MemCeiling)
	}
}

func TestSnapshotKeyRejected(t *testing.T) {
	f := newFake(t)
	o := Snapshot(t.Context(), 1, "studio", adapter(f, "sk-wrong"))
	if o.State != StateAuth {
		t.Errorf("State = %q, want %q", o.State, StateAuth)
	}
}

func TestSnapshotDown(t *testing.T) {
	f := newFake(t)
	a := adapter(f, testKey)
	f.srv.Close()
	o := Snapshot(t.Context(), 1, "studio", a)
	if o.State != StateDown || len(o.Errors) == 0 {
		t.Errorf("State = %q, errors = %v", o.State, o.Errors)
	}
}

func TestSnapshotDeviceMissing(t *testing.T) {
	f := newFake(t)
	f.override["/admin/api/device-info"] = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) }
	o := Snapshot(t.Context(), 1, "studio", adapter(f, testKey))
	if o.State != StateRunning || o.Device != nil {
		t.Fatalf("State = %q, Device = %+v", o.State, o.Device)
	}
	if !strings.Contains(o.Errors["device"], "Not available on this oMLX version") {
		t.Errorf("device error = %q", o.Errors["device"])
	}
	if o.Version != "0.7.3" || len(o.Models) != 2 {
		t.Errorf("rest of the snapshot lost: %+v", o)
	}
}

func TestSnapshotSlowEndpointBounded(t *testing.T) {
	f := newFake(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	f.override["/admin/api/activity"] = func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
	}
	start := time.Now()
	o := Snapshot(t.Context(), 1, "studio", adapter(f, testKey))
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("Snapshot took %v", d)
	}
	if o.Errors["activity"] == "" || o.State != StateRunning {
		t.Errorf("State = %q, errors = %v", o.State, o.Errors)
	}
}

func TestMemStateFor(t *testing.T) {
	const g = int64(1e9)
	cases := []struct {
		name                   string
		used, ceil, soft, hard int64
		enabled                bool
		want                   MemState
	}{
		{"disabled, below ceiling", 30 * g, 54 * g, 0, 0, false, MemOK},
		{"disabled, at ceiling", 54 * g, 54 * g, 0, 0, false, MemHard},
		{"disabled, just under 90%", 48 * g, 54 * g, 0, 0, false, MemOK},
		{"disabled, at 90%", 486 * g / 10, 54 * g, 0, 0, false, MemSoft},
		{"below soft", 30 * g, 54 * g, 40 * g, 48 * g, true, MemOK},
		{"at soft", 40 * g, 54 * g, 40 * g, 48 * g, true, MemSoft},
		{"past hard", 49 * g, 54 * g, 40 * g, 48 * g, true, MemHard},
		{"no ceiling known", 10 * g, 0, 0, 0, false, MemOK},
	}
	for _, c := range cases {
		if got := MemStateFor(c.used, c.ceil, c.soft, c.hard, c.enabled); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
