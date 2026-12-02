package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The dashboard's engine-status card polls this endpoint; it must answer from
// the probe cache without blocking on an upstream, and 401 without a session.

func TestAdminPanelEnginesRequiresSession(t *testing.T) {
	withSessionStore(t)
	rec := httptest.NewRecorder()
	handleAdminPanelEngines(rec, httptest.NewRequest(http.MethodGet, "/admin/panel/engines", nil))
	if rec.Code != 401 {
		t.Errorf("status = %d, want 401 without an admin session", rec.Code)
	}
}

func TestAdminPanelEnginesServesProbeCache(t *testing.T) {
	withSessionStore(t)
	resetProbeCache(t)
	ec := EngineConfig{ID: 1, Name: "mac", Type: EngineOpenAICompat, BaseURL: "http://127.0.0.1:1234"}
	fake := &fakeEngine{models: []string{"qwen3-8b", "gemma-3-12b"}}
	prev := engineCachePtr.Load()
	engineCachePtr.Store(&engineCache{engines: []EngineConfig{ec}, adapters: map[int]Engine{1: fake}})
	t.Cleanup(func() { engineCachePtr.Store(prev) })

	// Seed the probe cache so the handler answers from it without probing.
	probeEngineCached(1, fake)

	rec := httptest.NewRecorder()
	handleAdminPanelEngines(rec, adminGet(t, "/admin/panel/engines"))
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body struct {
		Engines []struct {
			ID     int      `json:"id"`
			Name   string   `json:"name"`
			Type   string   `json:"type"`
			URL    string   `json:"url"`
			Status bool     `json:"status"`
			Models []string `json:"models"`
		} `json:"engines"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(body.Engines) != 1 {
		t.Fatalf("engines = %d, want 1", len(body.Engines))
	}
	e := body.Engines[0]
	if e.ID != 1 || e.Name != "mac" || e.Type != EngineOpenAICompat {
		t.Errorf("engine = %+v", e)
	}
	if !e.Status {
		t.Error("status = false, want true (fake engine is up)")
	}
	if len(e.Models) != 2 || e.Models[0] != "qwen3-8b" {
		t.Errorf("models = %v", e.Models)
	}
	if e.URL != "http://127.0.0.1:1234" {
		t.Errorf("url = %q, want the engine endpoint", e.URL)
	}
}

func TestAdminPanelEnginesEmptyFleet(t *testing.T) {
	withSessionStore(t)
	resetProbeCache(t)
	prev := engineCachePtr.Load()
	engineCachePtr.Store(&engineCache{engines: []EngineConfig{}, adapters: map[int]Engine{}})
	t.Cleanup(func() { engineCachePtr.Store(prev) })

	rec := httptest.NewRecorder()
	handleAdminPanelEngines(rec, adminGet(t, "/admin/panel/engines"))
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body struct {
		Engines []interface{} `json:"engines"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Engines == nil || len(body.Engines) != 0 {
		t.Errorf("engines = %v, want an empty (non-null) list", body.Engines)
	}
}
