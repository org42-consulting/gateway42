package omlx

import (
	"gateway42/internal/engine"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"
)

// mfluxHealthJSON is mfluxible 0.9.3's /health, as its routes/misc.py builds it.
const mfluxHealthJSON = `{"status":"ok","version":"0.9.3","model_loaded":true,
	"available":["z-image-turbo","flux2-klein-4b","flux2-klein-9b"],
	"model":{"name":"flux2-klein-4b","label":"FLUX.2-klein-4B","repo":"black-forest-labs/FLUX.2-klein-4B",
		"quantize":4,"default_steps":4,"supports_guidance":false,"default_guidance":null,
		"supports_negative_prompt":false,"supports_fractional_start":true,"supports_mask":true,
		"supports_image":true,"supports_lora":true,"supports_preview":true},
	"vlm":{"enabled":false,"worker_attached":false,"model_loaded":false},
	"memory":{"active_bytes":4600000000,"cache_bytes":300000000,"peak_bytes":9100000000}}`

// imageServer answers /health with body and records every path asked.
func imageServer(t *testing.T, status int, body string) (*httptest.Server, func() []string) {
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		if r.URL.Path != "/health" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(paths) }
}

func imageAdapter(url string) *engine.OpenAICompatAdapter {
	return engine.NewAdapter(engine.Config{ID: 3, Name: "mfluxible", Type: engine.TypeMfluxible, BaseURL: url + "/v1"}, 2)
}

func TestImageSnapshot(t *testing.T) {
	srv, asked := imageServer(t, 200, mfluxHealthJSON)
	o := ImageSnapshot(t.Context(), 3, "mfluxible", imageAdapter(srv.URL))
	if o.Kind != KindImage || o.State != StateRunning || o.Server != "mfluxible" || o.Version != "0.9.3" || o.EngineID != 3 {
		t.Fatalf("overview = %+v", o)
	}
	im := o.Image
	if im == nil || !im.ModelLoaded || len(im.Available) != 3 || im.Version != "0.9.3" {
		t.Fatalf("image = %+v", im)
	}
	m := im.Model
	if m == nil || m.Name != "flux2-klein-4b" || m.Title() != "FLUX.2-klein-4B" || m.Quantize != "4" ||
		m.DefaultSteps == nil || *m.DefaultSteps != 4 || m.SupportsMask == nil || !*m.SupportsMask ||
		m.SupportsGuidance == nil || *m.SupportsGuidance {
		t.Errorf("model = %+v", m)
	}
	if im.VLM == nil || im.VLM.Enabled || im.Memory == nil || *im.Memory.Active != 4600000000 ||
		*im.Memory.Cache != 300000000 || *im.Memory.Peak != 9100000000 {
		t.Errorf("vlm %+v, memory %+v", im.VLM, im.Memory)
	}
	if o.MemUsed != 4900000000 || len(o.Models) != 1 || o.Models[0].ID != "flux2-klein-4b" {
		t.Errorf("mem used %d, models %+v", o.MemUsed, o.Models)
	}
	if len(o.Checks) != 1 || o.Checks[0].Path != "/health" || !o.Checks[0].OK {
		t.Errorf("checks = %+v", o.Checks)
	}
	if got := asked(); !slices.Equal(got, []string{"/health"}) {
		t.Errorf("asked %v, want /health only", got)
	}
}

func TestImageSnapshotWithMissingNumbers(t *testing.T) {
	srv, _ := imageServer(t, 200, `{"status":"ok","version":"0.8.1","model_loaded":false,"available":["z-image-turbo"],
		"model":{"name":"z-image-turbo","label":null,"quantize":"4bit","default_steps":null,"supports_guidance":null},
		"memory":null}`)
	o := ImageSnapshot(t.Context(), 3, "mfluxible", imageAdapter(srv.URL))
	if o.State != StateRunning || o.Image == nil {
		t.Fatalf("overview = %+v", o)
	}
	m := o.Image.Model
	if m.Quantize != "4bit" || m.Title() != "z-image-turbo" || m.DefaultSteps != nil || m.SupportsGuidance != nil || m.SupportsMask != nil {
		t.Errorf("model = %+v", m)
	}
	if o.Image.Memory != nil || o.Image.VLM != nil || o.MemUsed >= 0 || len(o.Models) != 0 {
		t.Errorf("memory %+v, vlm %+v, mem used %d, models %+v: nothing may read 0", o.Image.Memory, o.Image.VLM, o.MemUsed, o.Models)
	}
}

func TestImageSnapshotStates(t *testing.T) {
	rejecting, _ := imageServer(t, 401, `{"detail":"Unauthorized"}`)
	if o := ImageSnapshot(t.Context(), 3, "m", imageAdapter(rejecting.URL)); o.State != StateAuth || o.Image != nil {
		t.Errorf("401 = %+v, want auth", o)
	}
	broken, _ := imageServer(t, 500, `oops`)
	if o := ImageSnapshot(t.Context(), 3, "m", imageAdapter(broken.URL)); o.State != StateDown || o.Errors["status"] == "" {
		t.Errorf("500 = %+v, want down with a reason", o)
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	if o := ImageSnapshot(t.Context(), 3, "m", imageAdapter(closed.URL)); o.State != StateDown {
		t.Errorf("closed port = %+v, want down", o)
	}
}

func TestLooksLikeImageHealth(t *testing.T) {
	for _, c := range []struct {
		name, body string
		want       bool
	}{
		{"mfluxible", mfluxHealthJSON, true},
		{"mfluxible without guidance", `{"model_loaded":false,"model":{"name":"x","quantize":8},"memory":{"active_bytes":0}}`, true},
		{"MTPLX", mtplxHealthJSON, false},
		{"oMLX", `{"status":"healthy","engine_pool":{"model_count":2}}`, false},
		{"model as text", `{"model_loaded":true,"model":"flux","memory":{}}`, false},
		{"no memory", `{"model_loaded":true,"model":{"quantize":4}}`, false},
		{"model_loaded as text", `{"model_loaded":"yes","model":{"quantize":4},"memory":{}}`, false},
		{"empty", `{}`, false},
		{"a list", `[1,2]`, false},
		{"not JSON", `ok`, false},
	} {
		if got := LooksLikeImageHealth([]byte(c.body)); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestCacheReadsByKind(t *testing.T) {
	srv, asked := imageServer(t, 200, mfluxHealthJSON)
	o := NewCache(time.Minute).Get(t.Context(), 3, "mfluxible", imageAdapter(srv.URL))
	if o.Kind != KindImage || o.Image == nil {
		t.Errorf("kind %q, image %v: an mfluxible engine must be read as one", o.Kind, o.Image)
	}
	if got := asked(); !slices.Equal(got, []string{"/health"}) {
		t.Errorf("asked %v", got)
	}
}

func TestCompatSnapshotMarksAnImageEngine(t *testing.T) {
	srv := compatServer(t, "", map[string]string{"/health": mfluxHealthJSON, "/v1/models": `{"data":[{"id":"flux2-klein-4b"}]}`})
	if o := CompatSnapshot(t.Context(), 2, "x", compatAdapter(srv.URL, "")); o.Server != "mfluxible" {
		t.Errorf("server = %q, want mfluxible", o.Server)
	}
	mtplx := compatServer(t, "", map[string]string{"/health": mtplxHealthJSON, "/v1/models": compatModelsJSON})
	if o := CompatSnapshot(t.Context(), 2, "x", compatAdapter(mtplx.URL, "")); o.Server == "mfluxible" {
		t.Error("MTPLX read as mfluxible")
	}
}
