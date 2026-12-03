package web

import (
	"encoding/json"
	"gateway42/internal/engine"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// settingsOMLX serves one model's settings: an empty PUT reads them, any
// other PUT is recorded as a write, and reset is recorded.
type settingsOMLX struct {
	srv    *httptest.Server
	mu     sync.Mutex
	writes []string
	resets int
}

const currentSettings = `{"settings":{"temperature":0.6,"top_p":null,"top_k":20,"repetition_penalty":null,"max_tokens":32768,
	"max_context_window":131072,"is_default":false,"is_pinned":true,"is_favorite":false,"is_hidden":false,
	"turboquant_kv_bits":8,"mtp_enabled":false,"turboquant_kv_scheme":"mse","dflash_enabled":null,"stops":["</s>"]}}`

func newSettingsOMLX(t *testing.T) *settingsOMLX {
	return newSettingsOMLXWith(t, currentSettings)
}

// newSettingsOMLXWith serves body as the model's current settings.
func newSettingsOMLXWith(t *testing.T, body string) *settingsOMLX {
	s := &settingsOMLX{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch {
		case strings.HasSuffix(r.URL.Path, "/settings/reset"):
			s.mu.Lock()
			s.resets++
			s.mu.Unlock()
			w.Write([]byte(`{}`))
		case strings.HasSuffix(r.URL.Path, "/settings") && r.Method == http.MethodPut:
			if strings.TrimSpace(string(b)) != "{}" {
				s.mu.Lock()
				s.writes = append(s.writes, string(b))
				s.mu.Unlock()
			}
			w.Write([]byte(body))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *settingsOMLX) written() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for _, w := range s.writes {
		var m map[string]any
		json.Unmarshal([]byte(w), &m)
		out = append(out, m)
	}
	return out
}

func withSettingsEngine(t *testing.T, s *settingsOMLX) {
	t.Helper()
	ec := engine.Config{ID: 1, Name: "studio", Type: engine.TypeOMLX, BaseURL: s.srv.URL, APIKey: liveKey}
	useEngines(t, []engine.Config{ec}, map[int]engine.Engine{1: engine.NewAdapter(ec, 2)})
}

func saveSettings(t *testing.T, changes string) *http.Request {
	return adminPost(t, "/admin/engines/1/models/settings", url.Values{"model": {"m"}, "changes": {changes}})
}

func TestSettingsViewSplit(t *testing.T) {
	var cur struct {
		Settings map[string]any `json:"settings"`
	}
	json.Unmarshal([]byte(currentSettings), &cur)
	v := buildSettingsView(1, "m", cur.Settings)
	var every []string
	for _, f := range v.Everyday {
		every = append(every, f.Key)
	}
	if strings.Join(every, ",") != "temperature,top_p,top_k,repetition_penalty,max_tokens,max_context_window,is_default" {
		t.Errorf("everyday = %v", every)
	}
	kinds := map[string]string{}
	var adv []string
	for _, f := range v.Advanced {
		adv = append(adv, f.Key)
		kinds[f.Key] = f.Kind
	}
	if strings.Join(adv, ",") != "dflash_enabled,mtp_enabled,stops,turboquant_kv_bits,turboquant_kv_scheme" {
		t.Errorf("advanced = %v (pin/fav/hidden must be excluded, sorted)", adv)
	}
	want := map[string]string{"dflash_enabled": "text", "mtp_enabled": "bool", "stops": "json", "turboquant_kv_bits": "number", "turboquant_kv_scheme": "text"}
	for k, w := range want {
		if kinds[k] != w {
			t.Errorf("%s kind = %q, want %q", k, kinds[k], w)
		}
	}
}

func TestSettingsPanelRenders(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withSettingsEngine(t, newSettingsOMLX(t))
	_, r := oneServer(t)
	rec := serve(r, adminGet(t, "/admin/engines/1/models/settings?model=m"))
	body := rec.Body.String()
	if rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	for _, want := range []string{`name="temperature"`, `max="2"`, `step="0.05"`, "Advanced", `name="turboquant_kv_bits"`, "Reset to defaults"} {
		if !strings.Contains(body, want) {
			t.Errorf("panel lacks %q", want)
		}
	}
	if strings.Contains(body, `name="is_pinned"`) {
		t.Error("panel offers is_pinned (owned by the row actions)")
	}
}

func TestSaveSendsOnlyChanged(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	s := newSettingsOMLX(t)
	withSettingsEngine(t, s)
	_, r := oneServer(t)
	if rec := serve(r, saveSettings(t, `{"temperature":0.7}`)); rec.Code != 200 {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	w := s.written()
	if len(w) != 1 || len(w[0]) != 1 || w[0]["temperature"] != 0.7 {
		t.Errorf("writes = %v", w)
	}
}

func TestSaveRejectsOutOfRange(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	s := newSettingsOMLX(t)
	withSettingsEngine(t, s)
	_, r := oneServer(t)
	for _, c := range []string{`{"top_p":1.5}`, `{"top_k":2.5}`, `{"max_tokens":0}`, `{"temperature":"hot"}`} {
		if rec := serve(r, saveSettings(t, c)); rec.Code != 400 {
			t.Errorf("%s: %d, want 400", c, rec.Code)
		}
	}
	if len(s.written()) != 0 {
		t.Errorf("invalid changes reached oMLX: %v", s.written())
	}
}

func TestSaveKeepsAdvancedTypes(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	s := newSettingsOMLX(t)
	withSettingsEngine(t, s)
	_, r := oneServer(t)
	if rec := serve(r, saveSettings(t, `{"turboquant_kv_bits":"4","mtp_enabled":"true","turboquant_kv_scheme":"mse2"}`)); rec.Code != 200 {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	w := s.written()
	if len(w) != 1 || w[0]["turboquant_kv_bits"] != 4.0 || w[0]["mtp_enabled"] != true || w[0]["turboquant_kv_scheme"] != "mse2" {
		t.Errorf("writes = %v", w)
	}
	if rec := serve(r, saveSettings(t, `{"stops":["x"]}`)); rec.Code != 400 {
		t.Errorf("read-only json key: %d, want 400", rec.Code)
	}
}

func TestSaveEmptyEverydayIsNull(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	s := newSettingsOMLX(t)
	withSettingsEngine(t, s)
	_, r := oneServer(t)
	serve(r, saveSettings(t, `{"top_k":""}`))
	w := s.written()
	if len(w) != 1 {
		t.Fatalf("writes = %v", w)
	}
	if v, ok := w[0]["top_k"]; !ok || v != nil {
		t.Errorf("top_k = %v (present %v), want null", v, ok)
	}
}

func TestSaveRejectsUnknownAndOwnedKeys(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	s := newSettingsOMLX(t)
	withSettingsEngine(t, s)
	_, r := oneServer(t)
	for _, c := range []string{`{"nope":1}`, `{"is_pinned":false}`, `not json`} {
		if rec := serve(r, saveSettings(t, c)); rec.Code != 400 {
			t.Errorf("%s: %d, want 400", c, rec.Code)
		}
	}
}

func TestResetPosts(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	s := newSettingsOMLX(t)
	withSettingsEngine(t, s)
	_, r := oneServer(t)
	rec := serve(r, adminPost(t, "/admin/engines/1/models/settings/reset", url.Values{"model": {"m"}}))
	if rec.Code != 200 || s.resets != 1 {
		t.Errorf("reset: %d, resets %d", rec.Code, s.resets)
	}
}

func TestSettingsNeedCSRF(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	withSettingsEngine(t, newSettingsOMLX(t))
	router := setupRouter()
	for _, p := range []string{"/admin/engines/1/models/settings", "/admin/engines/1/models/settings/reset"} {
		req := requestWithSession(t, http.MethodPost, p, map[interface{}]interface{}{"admin": true, csrfSessionKey: testCSRF})
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Body = io.NopCloser(strings.NewReader(`model=m&changes={}`))
		if rec := serve(router, req); rec.Code != http.StatusForbidden {
			t.Errorf("%s without token: %d, want 403", p, rec.Code)
		}
	}
}

// The browser's diff can report a key whose value did not really change: an
// empty text box for a "" setting comes back null, an unticked box for an
// unset boolean comes back false. Saving those would reset the setting, so
// the server drops them.
func TestSaveDropsUnchanged(t *testing.T) {
	cases := []struct{ settings, changes string }{
		{currentSettings, `{"temperature":0.6,"is_default":false,"top_p":"","turboquant_kv_scheme":"mse"}`},
		{`{"settings":{"is_default":null,"note":"","top_k":null}}`, `{"is_default":false,"note":null,"top_k":""}`},
	}
	for _, c := range cases {
		withTestDB(t)
		withSessionStore(t)
		s := newSettingsOMLXWith(t, c.settings)
		withSettingsEngine(t, s)
		_, r := oneServer(t)
		rec := serve(r, saveSettings(t, c.changes))
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Nothing changed") || len(s.written()) != 0 {
			t.Errorf("%s: %d %s, writes %v", c.changes, rec.Code, rec.Body, s.written())
		}
	}
}

// An advanced setting that is null has a text box; what is typed there is
// sent as the JSON literal it spells, so "false" is false, not the string
// "false" (which oMLX would read as true).
func TestSaveNullAdvancedParsesLiterals(t *testing.T) {
	for typed, want := range map[string]any{"false": false, "true": true, "12": 12.0, "0.5": 0.5, "fast": "fast"} {
		withTestDB(t)
		withSessionStore(t)
		s := newSettingsOMLX(t)
		withSettingsEngine(t, s)
		_, r := oneServer(t)
		changes, _ := json.Marshal(map[string]string{"dflash_enabled": typed})
		serve(r, saveSettings(t, string(changes)))
		if w := s.written(); len(w) != 1 || w[0]["dflash_enabled"] != want {
			t.Errorf("typed %q: writes %v, want %#v", typed, w, want)
		}
	}
}

// NaN and infinities parse as floats but are no setting value: they would
// slip past the range checks and fail later as an unreachable oMLX.
func TestSaveRejectsNonFinite(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	s := newSettingsOMLX(t)
	withSettingsEngine(t, s)
	_, r := oneServer(t)
	for _, c := range []string{`{"temperature":"NaN"}`, `{"top_k":"Inf"}`, `{"max_tokens":"+Inf"}`, `{"turboquant_kv_bits":"-Inf"}`} {
		if rec := serve(r, saveSettings(t, c)); rec.Code != 400 {
			t.Errorf("%s: %d %s, want 400", c, rec.Code, rec.Body)
		}
	}
	if len(s.written()) != 0 {
		t.Errorf("non-finite values reached oMLX: %v", s.written())
	}
}

func TestSettingsPanelNeedsModel(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	s := newSettingsOMLX(t)
	withSettingsEngine(t, s)
	_, r := oneServer(t)
	if rec := serve(r, adminGet(t, "/admin/engines/1/models/settings")); rec.Code != 400 {
		t.Errorf("no model: %d, want 400", rec.Code)
	}
}
