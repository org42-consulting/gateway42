package omlx

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// recorder captures the requests a fake oMLX receives: method, escaped path
// and body.
type recorder struct {
	fake *fakeOMLX
	reqs []string
}

func newRecorder(t *testing.T, path string, reply string) *recorder {
	rc := &recorder{fake: newFake(t)}
	h := func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		rc.fake.mu.Lock()
		rc.reqs = append(rc.reqs, strings.TrimSpace(r.Method+" "+r.URL.EscapedPath()+" "+string(b)))
		rc.fake.mu.Unlock()
		w.Write([]byte(reply))
	}
	rc.fake.override[path] = h
	return rc
}

// catchAll routes every request through h, whatever its path.
func catchAll(t *testing.T, h http.HandlerFunc) *fakeOMLX {
	f := newFake(t)
	f.all = h
	return f
}

func TestModelsDecodesAll(t *testing.T) {
	f := newFake(t)
	f.override["/v1/models/status"] = func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"final_ceiling":54000000000,"current_model_memory":1,"load_seconds_per_gb_estimate":2.1,"models":[
			{"id":"a","is_hidden":true},{"id":"b","is_favorite":true},{"id":"c","loaded":true}]}`))
	}
	ms, err := Models(t.Context(), adapter(f, testKey))
	if err != nil {
		t.Fatal(err)
	}
	if len(ms.Models) != 3 || ms.LoadSecondsPerGb != 2.1 || !ms.Models[0].IsHidden || !ms.Models[1].IsFavorite {
		t.Errorf("models = %+v", ms)
	}
}

func TestModelActionCalls(t *testing.T) {
	cases := []struct{ action, want string }{
		{"load", "POST /v1/models/m/load"},
		{"unload", "POST /v1/models/m/unload"},
		{"delete", "DELETE /admin/api/hf/models/m"},
		{"pin", `PUT /admin/api/models/m/settings {"is_pinned":true}`},
		{"unpin", `PUT /admin/api/models/m/settings {"is_pinned":false}`},
		{"favorite", `PUT /admin/api/models/m/settings {"is_favorite":true}`},
		{"unfavorite", `PUT /admin/api/models/m/settings {"is_favorite":false}`},
		{"hide", `PUT /admin/api/models/m/settings {"is_hidden":true}`},
		{"unhide", `PUT /admin/api/models/m/settings {"is_hidden":false}`},
	}
	for _, c := range cases {
		var got []string
		f := catchAll(t, func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			got = append(got, strings.TrimSpace(r.Method+" "+r.URL.EscapedPath()+" "+string(b)))
			w.Write([]byte(`{}`))
		})
		if err := ModelAction(t.Context(), adapter(f, testKey), c.action, "m"); err != nil {
			t.Errorf("%s: %v", c.action, err)
		}
		if len(got) != 1 || got[0] != c.want {
			t.Errorf("%s: calls %q, want %q", c.action, got, c.want)
		}
	}
	var calls int
	f := catchAll(t, func(w http.ResponseWriter, r *http.Request) { calls++ })
	if err := ModelAction(t.Context(), adapter(f, testKey), "explode", "m"); !errors.Is(err, ErrUnknownAction) || calls != 0 {
		t.Errorf("unknown action: err %v, calls %d", err, calls)
	}
}

func TestModelActionEscapesID(t *testing.T) {
	var path string
	f := catchAll(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.EscapedPath()
		w.Write([]byte(`{}`))
	})
	if err := ModelAction(t.Context(), adapter(f, testKey), "unload", "mlx-community/Qwen3 8B%"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(path, "mlx-community%2FQwen3%208B%25") {
		t.Errorf("escaped path = %q", path)
	}
}

func TestModelSettingsReadsViaEmptyPut(t *testing.T) {
	rc := newRecorder(t, "/admin/api/models/m/settings", `{"settings":{"temperature":0.6,"is_pinned":true}}`)
	s, err := ModelSettings(t.Context(), adapter(rc.fake, testKey), "m")
	if err != nil {
		t.Fatal(err)
	}
	if len(rc.reqs) != 1 || rc.reqs[0] != "PUT /admin/api/models/m/settings {}" {
		t.Errorf("requests = %q", rc.reqs)
	}
	if s["temperature"] != 0.6 || s["is_pinned"] != true {
		t.Errorf("settings = %v", s)
	}
}

func TestSaveModelSettingsSendsOnlyChanges(t *testing.T) {
	rc := newRecorder(t, "/admin/api/models/m/settings", `{"settings":{}}`)
	if err := SaveModelSettings(t.Context(), adapter(rc.fake, testKey), "m", map[string]any{"temperature": 0.7, "top_k": nil}); err != nil {
		t.Fatal(err)
	}
	if len(rc.reqs) != 1 {
		t.Fatalf("requests = %q", rc.reqs)
	}
	body := strings.TrimPrefix(rc.reqs[0], "PUT /admin/api/models/m/settings ")
	var got map[string]any
	if err := json.Unmarshal([]byte(body), &got); err != nil || len(got) != 2 || got["temperature"] != 0.7 || got["top_k"] != nil {
		t.Errorf("body = %s (%v)", body, err)
	}
	if _, ok := got["top_k"]; !ok {
		t.Error("top_k: null was dropped")
	}
}

func TestResetModelSettingsPosts(t *testing.T) {
	rc := newRecorder(t, "/admin/api/models/m/settings/reset", `{}`)
	if err := ResetModelSettings(t.Context(), adapter(rc.fake, testKey), "m"); err != nil {
		t.Fatal(err)
	}
	if len(rc.reqs) != 1 || rc.reqs[0] != "POST /admin/api/models/m/settings/reset" {
		t.Errorf("requests = %q", rc.reqs)
	}
}

func TestCacheInvalidate(t *testing.T) {
	f := newFake(t)
	c := NewCache(time.Minute)
	a := adapter(f, testKey)
	c.Get(t.Context(), 1, "studio", a)
	c.Invalidate(1)
	c.Get(t.Context(), 1, "studio", a)
	if n := f.hit("/api/status"); n != 2 {
		t.Errorf("/api/status fetched %d times after Invalidate, want 2", n)
	}
}
