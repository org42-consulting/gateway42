package omlx

import (
	"net/http"
	"testing"
)

// liveFake is an oMLX with the given models and activity rows.
func liveFake(t *testing.T, models, activity string) *fakeOMLX {
	f := newFake(t)
	f.override["/v1/models/status"] = func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"final_ceiling":54000000000,"load_seconds_per_gb_estimate":1.5,"models":[` + models + `]}`))
	}
	f.override["/admin/api/activity"] = func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"active_models":{"models":[` + activity + `]}}`))
	}
	return f
}

// Row shapes as oMLX 0.8.6 sends them (admin/routes.py, _build_active_models_data).
func TestSnapshotReadsLiveRows(t *testing.T) {
	f := liveFake(t, `{"id":"a","loaded":true,"external_engine":"splash"},{"id":"b","loaded":true,"external_engine":null}`,
		`{"id":"a","active_requests":2,"waiting_requests":0,"prefilling":[],"generating":[
			{"request_id":"1","generated_tokens":90,"tokens_per_second":31.5},{"request_id":"2","generated_tokens":4,"tokens_per_second":10.0}]},
		 {"id":"b","active_requests":1,"waiting_requests":0,"generating":[],"prefilling":[
			{"request_id":"3","processed":500,"total":2000,"speed":800.0,"eta":1.9}]}`)
	o := Snapshot(t.Context(), 1, "studio", adapter(f, testKey))
	if len(o.Models) != 2 {
		t.Fatalf("models = %+v", o.Models)
	}
	a, b := o.Models[0], o.Models[1]
	if a.LiveTPS != 41.5 || a.Doing() != "generating" || !a.Splash || a.PrefillPct != -1 {
		t.Errorf("a = %+v doing %q", a, a.Doing())
	}
	if b.PrefillPct != 25 || b.Doing() != "prefilling" || b.Splash || b.LiveTPS != -1 {
		t.Errorf("b = %+v doing %q", b, b.Doing())
	}
	if o.LoadSecPerGiB != 1.5 {
		t.Errorf("LoadSecPerGiB = %v", o.LoadSecPerGiB)
	}
}

// An older oMLX counts its requests without saying how fast they go.
func TestSnapshotWithoutLiveRows(t *testing.T) {
	f := liveFake(t, `{"id":"a","loaded":true}`, `{"id":"a","active_requests":1,"prefilling":[],"generating":[{}]}`)
	a := Snapshot(t.Context(), 1, "studio", adapter(f, testKey)).Models[0]
	if a.LiveTPS != -1 || a.PrefillPct != -1 || a.Doing() != "generating" {
		t.Errorf("a = %+v doing %q", a, a.Doing())
	}
}

// What a model does is not known when oMLX did not say; that is not idle.
func TestSnapshotWithoutActivityIsNotIdle(t *testing.T) {
	f := liveFake(t, `{"id":"a","loaded":true}`, ``)
	if a := Snapshot(t.Context(), 1, "studio", adapter(f, testKey)).Models[0]; a.Doing() != "" {
		t.Errorf("doing = %q, want nothing", a.Doing())
	}
}

// oMLX lists an exposed profile beside its model, with a copy of the model's
// figures: it is the same weights in memory.
func TestSnapshotCountsAProfileOnce(t *testing.T) {
	f := liveFake(t, `{"id":"a","loaded":true,"actual_size":18000000000},
		{"id":"a:fast","source_model_id":"a","loaded":true,"actual_size":18000000000}`, ``)
	o := Snapshot(t.Context(), 1, "studio", adapter(f, testKey))
	if len(o.Models) != 1 || o.Models[0].ID != "a" {
		t.Errorf("models = %+v, want a alone", o.Models)
	}
}

func TestDoingPrecedence(t *testing.T) {
	for want, m := range map[string]LoadedModel{
		"loading":    {Loading: true, Prefilling: 1},
		"prefilling": {Prefilling: 1, Generating: 1, Active: 2},
		"generating": {Generating: 1, Active: 1},
		"active":     {Active: 1},
		"idle":       {IdleSeconds: 3},
	} {
		if got := m.Doing(); got != want {
			t.Errorf("Doing(%+v) = %q, want %q", m, got, want)
		}
	}
}
