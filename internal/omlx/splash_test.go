package omlx

import (
	"net/http"
	"testing"
)

// The shape of oMLX 0.8.6's answer (admin/routes.py, _splash_status), with the
// kind of secret that sits beside it.
const splashSettings = `{"auth":{"api_key":"main-secret"},"external_engines":{"splash":{
	"available":true,"path":"/opt/homebrew/bin/splash","version":"1.6.1","label":"Splash","reason":"","models":[
	{"id":"Qwen4-35B","memory_bytes":38000000000,"memory_budget_bytes":45000000000,"log_path":"/x/splash.log"}]}}}`

func answer(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) }
}

func TestGetSplash(t *testing.T) {
	f := newFake(t)
	f.override[splashPath] = answer(splashSettings)
	s, err := GetSplash(t.Context(), adapter(f, testKey))
	if err != nil || s == nil || s.Version != "1.6.1" || s.Label != "Splash" || len(s.Models) != 1 {
		t.Fatalf("splash = %+v, %v", s, err)
	}
	if m := s.Models[0]; m != (SplashModel{ID: "Qwen4-35B", MemoryBytes: 38e9, Budget: 45e9}) {
		t.Errorf("model = %+v", m)
	}
}

// Splash says nothing yet of a model it is still starting.
func TestGetSplashWithoutFigures(t *testing.T) {
	f := newFake(t)
	f.override[splashPath] = answer(`{"external_engines":{"splash":{"available":true,"version":null,"label":null,
		"models":[{"id":"a","memory_bytes":null,"memory_budget_bytes":null}]}}}`)
	s, err := GetSplash(t.Context(), adapter(f, testKey))
	if err != nil || s == nil || len(s.Models) != 1 || s.Models[0] != (SplashModel{ID: "a"}) {
		t.Errorf("splash = %+v, %v", s, err)
	}
}

func TestGetSplashOnOlderOMLX(t *testing.T) {
	f := newFake(t)
	f.override[splashPath] = answer(`{"auth":{}}`)
	if s, err := GetSplash(t.Context(), adapter(f, testKey)); s != nil || err != nil {
		t.Errorf("splash = %+v, %v; want none and no error", s, err)
	}
}

func TestSnapshotAsksForSplashOnlyWhenServing(t *testing.T) {
	f := liveFake(t, `{"id":"a","loaded":true,"external_engine":null},{"id":"b","loaded":false,"external_engine":"splash"}`, ``)
	f.override[splashPath] = answer(splashSettings)
	if o := Snapshot(t.Context(), 1, "studio", adapter(f, testKey)); o.Splash != nil || f.hit(splashPath) != 0 {
		t.Errorf("splash = %+v after %d reads, want none", o.Splash, f.hit(splashPath))
	}

	f = liveFake(t, `{"id":"a","loaded":true,"external_engine":"splash"}`, ``)
	f.override[splashPath] = answer(splashSettings)
	if o := Snapshot(t.Context(), 1, "studio", adapter(f, testKey)); o.Splash == nil || f.hit(splashPath) != 1 {
		t.Errorf("splash = %+v after %d reads, want one read", o.Splash, f.hit(splashPath))
	}
}

// The Splash line is an extra: losing it is not an error of the engine.
func TestSnapshotWithoutSplashAnswerHasNoError(t *testing.T) {
	f := liveFake(t, `{"id":"a","loaded":true,"external_engine":"splash"}`, ``)
	o := Snapshot(t.Context(), 1, "studio", adapter(f, testKey)) // 404 on global-settings
	if o.Splash != nil || o.Errors != nil || o.State != StateRunning {
		t.Errorf("splash = %+v, errors = %v, state = %s", o.Splash, o.Errors, o.State)
	}
}
