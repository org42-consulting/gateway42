package web

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
)

const ciKey = "omlx-0123456789abcdef0123456789abcdef"

// captureLog sends slog output to a buffer for the test.
func captureLog(t *testing.T) func() string {
	t.Helper()
	var mu sync.Mutex
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(lockedWriter{&mu, &buf}, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return func() string { mu.Lock(); defer mu.Unlock(); return buf.String() }
}

type lockedWriter struct {
	mu *sync.Mutex
	b  *bytes.Buffer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func keyFrom(t *testing.T, body string) string {
	t.Helper()
	var r struct {
		OK  bool   `json:"ok"`
		Key string `json:"key"`
	}
	if err := json.Unmarshal([]byte(body), &r); err != nil || !r.OK {
		t.Fatalf("answer %s", body)
	}
	return r.Key
}

func TestSubKeysListMasked(t *testing.T) {
	_, r := configSetup(t)
	body := serve(r, adminGet(t, "/admin/engines/1/config")).Body.String()
	sk := between(body, `cfg-subkeys"`, `</section>`)
	for _, want := range []string{"ci", "…cdef", subKeyFingerprint(ciKey), "2026-11-30"} {
		if !strings.Contains(sk, want) {
			t.Errorf("sub-keys section lacks %q: %s", want, sk)
		}
	}
	if strings.Contains(body, ciKey) || strings.Contains(body, "0123456789abcdef0123") {
		t.Error("the page carries the sub-key itself")
	}
}

func TestSubKeyCreate(t *testing.T) {
	c, r := configSetup(t)
	logs := captureLog(t)
	rec := serve(r, adminPost(t, "/admin/engines/1/subkeys", url.Values{"name": {"laptop"}}))
	if rec.Code != 200 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	k := keyFrom(t, rec.Body.String())
	if !regexp.MustCompile(`^omlx-[0-9a-f]{32}$`).MatchString(k) {
		t.Errorf("new key %q", k)
	}
	w := c.written()
	var sent map[string]string
	if len(w) == 1 {
		json.Unmarshal([]byte(strings.TrimPrefix(w[0], "POST /admin/api/sub-keys ")), &sent)
	}
	if len(w) != 1 || sent["key"] != k || sent["name"] != "laptop" {
		t.Errorf("oMLX got %q", w)
	}
	if strings.Contains(logs(), k) {
		t.Error("the new key reached the log")
	}
	if !strings.Contains(logs(), "subkey-create") {
		t.Errorf("no log line for the action: %s", logs())
	}
}

func TestSubKeyRotate(t *testing.T) {
	c, r := configSetup(t)
	rec := serve(r, adminPost(t, "/admin/engines/1/subkeys/"+subKeyFingerprint(ciKey)+"/rotate", nil))
	if rec.Code != 200 {
		t.Fatalf("rotate: %d %s", rec.Code, rec.Body)
	}
	k := keyFrom(t, rec.Body.String())
	w := c.written()
	if len(w) != 2 || !strings.HasPrefix(w[0], "POST /admin/api/sub-keys") || !strings.Contains(w[0], k) || !strings.Contains(w[0], `"name":"ci"`) ||
		!strings.HasPrefix(w[1], "DELETE /admin/api/sub-keys") || !strings.Contains(w[1], ciKey) {
		t.Errorf("rotate: create the new key first, then delete the old one; got %q", w)
	}
}

func TestSubKeyDelete(t *testing.T) {
	c, r := configSetup(t)
	rec := serve(r, adminPost(t, "/admin/engines/1/subkeys/"+subKeyFingerprint(ciKey)+"/delete", nil))
	if w := c.written(); rec.Code != 200 || len(w) != 1 || !strings.Contains(w[0], ciKey) || !strings.HasPrefix(w[0], "DELETE") {
		t.Errorf("delete: %d, writes %q", rec.Code, w)
	}
}

func TestSubKeyDeleteUnknownFingerprint(t *testing.T) {
	c, r := configSetup(t)
	for _, act := range []string{"delete", "rotate"} {
		if rec := serve(r, adminPost(t, "/admin/engines/1/subkeys/abcdefabcdef/"+act, nil)); rec.Code != 404 {
			t.Errorf("%s of an unknown sub-key: %d, want 404", act, rec.Code)
		}
	}
	if w := c.written(); len(w) != 0 {
		t.Errorf("writes %q", w)
	}
}

func TestSubKeyNameRequired(t *testing.T) {
	c, r := configSetup(t)
	if rec := serve(r, adminPost(t, "/admin/engines/1/subkeys", url.Values{"name": {"  "}})); rec.Code != 400 || len(c.written()) != 0 {
		t.Errorf("blank name: %d, writes %q", rec.Code, c.written())
	}
}

// TestSubKeyNameCountsCharacters: 21 CJK characters are 63 bytes but well
// within "up to 60 characters".
func TestSubKeyNameCountsCharacters(t *testing.T) {
	_, r := configSetup(t)
	if rec := serve(r, adminPost(t, "/admin/engines/1/subkeys", url.Values{"name": {strings.Repeat("鍵", 21)}})); rec.Code != 200 {
		t.Errorf("21-character name: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(r, adminPost(t, "/admin/engines/1/subkeys", url.Values{"name": {strings.Repeat("k", 61)}})); rec.Code != 400 {
		t.Errorf("61-character name: %d", rec.Code)
	}
}

// TestNewKeyBoxOutsideReloadedBody: the new key is shown in a box the config
// reload does not replace, so a failed reload cannot take the key with it.
func TestNewKeyBoxOutsideReloadedBody(t *testing.T) {
	_, r := configSetup(t)
	shell := serve(r, adminGet(t, "/admin/engines/config?engine=1")).Body.String()
	body := serve(r, adminGet(t, "/admin/engines/1/config")).Body.String()
	if !strings.Contains(shell, `id="cfg-newkey"`) || strings.Contains(body, `id="cfg-newkey"`) {
		t.Errorf("new-key box: in shell %v, in reloaded body %v", strings.Contains(shell, `id="cfg-newkey"`), strings.Contains(body, `id="cfg-newkey"`))
	}
}
