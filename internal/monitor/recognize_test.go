package monitor

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gateway42/internal/engine"
	"gateway42/internal/omlx"
	"gateway42/internal/store"
)

// recognition stands up a database, a registry saving to it, and engines.
func recognition(t *testing.T, cfgs ...engine.Config) (*engine.Registry, *store.Store) {
	t.Helper()
	st, err := store.Open(store.Options{DBPath: filepath.Join(t.TempDir(), "gateway.db")})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	reg := engine.New(engine.Options{Settings: st, Concurrency: 2})
	if err := reg.Save(cfgs); err != nil {
		t.Fatalf("save engines: %v", err)
	}
	return reg, st
}

func typeOf(t *testing.T, reg *engine.Registry, id int) string {
	t.Helper()
	saved, err := reg.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range saved {
		if c.ID == id {
			return c.Type
		}
	}
	return ""
}

var looksLikeMflux = omlx.Overview{State: omlx.StateRunning, Server: "mfluxible"}

func TestRecognitionSwitchesOnlyALocalMfluxible(t *testing.T) {
	for _, c := range []struct {
		name    string
		cfg     engine.Config
		o       omlx.Overview
		switch_ bool
	}{
		{"local mfluxible", engine.Config{ID: 3, Name: "mfluxible", Type: engine.TypeOpenAICompat, BaseURL: "http://127.0.0.1:8420/v1"}, looksLikeMflux, true},
		{"remote mfluxible", engine.Config{ID: 3, Name: "mfluxible", Type: engine.TypeOpenAICompat, BaseURL: "http://10.0.0.5:8420/v1"}, looksLikeMflux, false},
		{"local MTPLX", engine.Config{ID: 3, Name: "mtplx", Type: engine.TypeOpenAICompat, BaseURL: "http://127.0.0.1:8090/v1"}, omlx.Overview{State: omlx.StateRunning, Server: "MTPLX"}, false},
		{"plain server", engine.Config{ID: 3, Name: "lm", Type: engine.TypeOpenAICompat, BaseURL: "http://localhost:1234/v1"}, omlx.Overview{State: omlx.StateRunning}, false},
		{"oMLX typed right", engine.Config{ID: 3, Name: "oMLX", Type: engine.TypeOMLX, BaseURL: "http://127.0.0.1:8000"}, looksLikeMflux, false},
	} {
		reg, st := recognition(t, c.cfg)
		got, err := recognize(reg, st, c.cfg, c.o, time.Now())
		if err != nil || got != c.switch_ {
			t.Errorf("%s: recognize = %v, %v; want %v", c.name, got, err, c.switch_)
		}
		want := c.cfg.Type
		if c.switch_ {
			want = engine.TypeMfluxible
		}
		if typ := typeOf(t, reg, 3); typ != want {
			t.Errorf("%s: saved type %q, want %q", c.name, typ, want)
		}
	}
}

func TestRecognitionHappensOnce(t *testing.T) {
	cfg := engine.Config{ID: 3, Name: "mfluxible", Type: engine.TypeOpenAICompat, BaseURL: "http://127.0.0.1:8420/v1"}
	other := engine.Config{ID: 1, Name: "oMLX", Type: engine.TypeOMLX, BaseURL: "http://127.0.0.1:8000"}
	reg, st := recognition(t, other, cfg)
	if ok, err := recognize(reg, st, cfg, looksLikeMflux, time.Now()); !ok || err != nil {
		t.Fatalf("first read: %v, %v", ok, err)
	}
	// The admin sets it back by hand: that is a choice, not a mistake to fix.
	if err := reg.Save([]engine.Config{other, cfg}); err != nil {
		t.Fatal(err)
	}
	if ok, err := recognize(reg, st, cfg, looksLikeMflux, time.Now()); ok || err != nil {
		t.Errorf("second read: %v, %v; want left alone", ok, err)
	}
	if typ := typeOf(t, reg, 3); typ != engine.TypeOpenAICompat {
		t.Errorf("type %q after the admin set it back", typ)
	}
	if typ := typeOf(t, reg, 1); typ != engine.TypeOMLX {
		t.Errorf("the other engine became %q", typ)
	}
}

func TestRecognitionNotesTheTimeline(t *testing.T) {
	cfg := engine.Config{ID: 3, Name: "mfluxible", Type: engine.TypeOpenAICompat, BaseURL: "http://127.0.0.1:8420/v1"}
	reg, st := recognition(t, cfg)
	now := time.Unix(1_800_000_000, 0)
	if _, err := recognize(reg, st, cfg, looksLikeMflux, now); err != nil {
		t.Fatal(err)
	}
	got, err := st.AlertEvents(store.AlertQuery{From: now.Add(-time.Hour)})
	if err != nil || len(got) != 1 {
		t.Fatalf("events = %+v, %v", got, err)
	}
	e := got[0]
	if e.Key != "engine_recognised" || e.Subject != "engine:3" || e.Peak != "info" || e.ClearedAt.IsZero() ||
		e.Text != "gateway42 recognised mfluxible as the image engine (it was saved as OpenAI-compatible)" {
		t.Errorf("note = %+v", e)
	}
}

func TestRecognitionLeavesRoutingAlone(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Write([]byte(`{"object":"list","data":[{"id":"flux2-klein-4b","object":"model"}]}`))
		case "/health":
			w.Write([]byte(`{"status":"ok","model_loaded":true,"model":{"name":"flux2-klein-4b","quantize":4},"memory":{"active_bytes":1}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	local := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1) + "/v1"
	cfg := engine.Config{ID: 3, Name: "mfluxible", Type: engine.TypeOpenAICompat, BaseURL: local}
	reg, st := recognition(t, cfg)
	route := func() []string {
		var names []string
		for _, e := range reg.RouteModel("flux2-klein-4b") {
			names = append(names, e.Name())
		}
		return names
	}
	before := route()
	src := NewSources(reg, omlx.NewCache(time.Millisecond), &nullRunner{}, st)
	if r := src.ReadEngine(t.Context(), cfg); r.State != "running" {
		t.Fatalf("reading = %+v", r)
	}
	if typ := typeOf(t, reg, 3); typ != engine.TypeMfluxible {
		t.Fatalf("type %q: the read did not recognise it", typ)
	}
	if after := route(); len(before) != 1 || strings.Join(after, ",") != strings.Join(before, ",") {
		t.Errorf("routes before %v, after %v", before, after)
	}
}
