package omlx

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// recordBody serves path with reply and records each request's method and body.
func recordBody(f *fakeOMLX, path, reply string) func() []string {
	var mu sync.Mutex
	var got []string
	f.mu.Lock()
	f.override[path] = func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, r.Method+" "+strings.TrimSpace(string(b)))
		mu.Unlock()
		w.Write([]byte(reply))
	}
	f.mu.Unlock()
	return func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), got...) }
}

func TestUpdateGlobalSettingsSendsFields(t *testing.T) {
	f := newFake(t)
	got := recordBody(f, "/admin/api/global-settings", `{"success":true,"message":"Saved; restart to apply port"}`)
	msg, err := UpdateGlobalSettings(t.Context(), adapter(f, testKey), map[string]any{"sampling_temperature": 0.7})
	if err != nil || msg != "Saved; restart to apply port" {
		t.Fatalf("msg %q err %v", msg, err)
	}
	if g := got(); len(g) != 1 || g[0] != `POST {"sampling_temperature":0.7}` {
		t.Errorf("sent %q", g)
	}
	recordBody(f, "/admin/api/global-settings", `{"success":false,"message":"bad port"}`)
	if _, err := UpdateGlobalSettings(t.Context(), adapter(f, testKey), map[string]any{"port": 1.0}); err == nil || !strings.Contains(err.Error(), "bad port") {
		t.Errorf("refused update: err %v", err)
	}
}

func TestSubKeysFromGlobalSettings(t *testing.T) {
	f := newFake(t)
	recordBody(f, "/admin/api/global-settings", `{"auth":{"api_key":"m","sub_keys":[{"key":"omlx-aaaa1111","name":"ci","created_at":"2026-11-30"}]}}`)
	ks, err := SubKeys(t.Context(), adapter(f, testKey))
	if err != nil || len(ks) != 1 || ks[0].Key != "omlx-aaaa1111" || ks[0].Name != "ci" || ks[0].CreatedAt != "2026-11-30" {
		t.Errorf("sub-keys %+v err %v", ks, err)
	}
}

func TestCreateAndDeleteSubKeySendKey(t *testing.T) {
	f := newFake(t)
	got := recordBody(f, "/admin/api/sub-keys", `{}`)
	a := adapter(f, testKey)
	if err := CreateSubKey(t.Context(), a, "k1", "ci"); err != nil {
		t.Fatal(err)
	}
	if err := DeleteSubKey(t.Context(), a, "k0"); err != nil {
		t.Fatal(err)
	}
	g := got()
	var c, d map[string]string
	if len(g) == 2 {
		json.Unmarshal([]byte(strings.TrimPrefix(g[0], "POST ")), &c)
		json.Unmarshal([]byte(strings.TrimPrefix(g[1], "DELETE ")), &d)
	}
	if len(g) != 2 || !strings.HasPrefix(g[0], "POST ") || c["key"] != "k1" || c["name"] != "ci" || !strings.HasPrefix(g[1], "DELETE ") || d["key"] != "k0" {
		t.Errorf("sent %q", g)
	}
}

func TestReloadAndClearStats(t *testing.T) {
	f := newFake(t)
	r := recordBody(f, "/admin/api/reload", `{}`)
	c := recordBody(f, "/admin/api/stats/clear", `{}`)
	a := adapter(f, testKey)
	if ReloadModels(t.Context(), a) != nil || ClearStats(t.Context(), a) != nil || len(r()) != 1 || len(c()) != 1 {
		t.Errorf("reload %q clear %q", r(), c())
	}
}
