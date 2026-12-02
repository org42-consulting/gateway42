package main

import (
	"container/list"
	"testing"
	"time"
)

// Tests for API key rotation: keyIsExpired / RotateAPIKey in auth.go and the
// key lookup in getUserByAPIKey (db.go). A new key is effective at once.

// Every withTestDB test starts its AUTOINCREMENT at 1, so an id:1 entry the
// user cache holds from one test's database is a different row in the next
// test's. Swap the package cache for a fresh one (restoring it on cleanup) so
// a lookup never resolves against another test's rows.
func resetUserCacheForTest(t *testing.T) {
	t.Helper()
	userCacheMu.Lock()
	prevLRU, prevIdx := userCacheLRU, userCacheIdx
	userCacheLRU = list.New()
	userCacheIdx = map[interface{}]*list.Element{}
	userCacheMu.Unlock()
	t.Cleanup(func() {
		userCacheMu.Lock()
		userCacheLRU, userCacheIdx = prevLRU, prevIdx
		userCacheMu.Unlock()
	})
}

// testUserID reads a user's ID by name through the writer pool.
func testUserID(t *testing.T, name string) int {
	t.Helper()
	var id int
	if err := db.QueryRow("SELECT id FROM users WHERE name = ?", name).Scan(&id); err != nil {
		t.Fatalf("lookup user %q: %v", name, err)
	}
	return id
}

func TestKeyIsExpired(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct {
		name      string
		expiresAt string
		want      bool
	}{
		{"empty means no expiry", "", false},
		{"future timestamp", now.Add(24 * time.Hour).Format(time.RFC3339), false},
		{"past timestamp", now.Add(-24 * time.Hour).Format(time.RFC3339), true},
		// A corrupted expiry must reject the key, not grant it forever.
		{"unparseable fails closed", "not-an-rfc3339-timestamp", true},
	}
	for _, c := range cases {
		if got := keyIsExpired(c.expiresAt); got != c.want {
			t.Errorf("%s: keyIsExpired(%q) = %v, want %v", c.name, c.expiresAt, got, c.want)
		}
	}
}

// A rotation is immediate: the old key stops resolving the moment it
// commits — even after a cached lookup — and the returned key is live.
func TestRotateAPIKeyIsEffectiveImmediately(t *testing.T) {
	withTestDB(t)
	resetUserCacheForTest(t)

	const oldKey = "raw-old-key"
	if err := createUser("rot-now", oldKey, 10); err != nil {
		t.Fatalf("createUser: %v", err)
	}
	uid := testUserID(t, "rot-now")

	// This lookup also caches the user under the old key's hash.
	if u, err := getUserByAPIKey(oldKey); err != nil || u == nil || u.ID != uid {
		t.Fatalf("pre-rotation lookup = (%+v, %v), want user %d", u, err, uid)
	}

	newKey, err := RotateAPIKey(uid)
	if err != nil {
		t.Fatalf("RotateAPIKey: %v", err)
	}
	if newKey == "" || newKey == oldKey {
		t.Fatalf("RotateAPIKey returned %q, want a fresh non-empty key", newKey)
	}

	if u, err := getUserByAPIKey(oldKey); u != nil {
		t.Errorf("old key still resolves after rotation: %+v (err=%v)", u, err)
	}
	if u, err := getUserByAPIKey(newKey); err != nil || u == nil || u.ID != uid {
		t.Errorf("new key = (%+v, %v), want user %d", u, err, uid)
	}
}

// A database that still holds an unexpired row from the old grace-period
// feature must not keep that old key alive: the table is no longer consulted.
func TestLegacyRotationRowIsIgnored(t *testing.T) {
	withTestDB(t)
	resetUserCacheForTest(t)

	const oldKey = "raw-legacy-key"
	if err := createUser("rot-legacy", oldKey, 10); err != nil {
		t.Fatalf("createUser: %v", err)
	}
	uid := testUserID(t, "rot-legacy")
	if _, err := RotateAPIKey(uid); err != nil {
		t.Fatalf("RotateAPIKey: %v", err)
	}
	future := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)
	if _, err := db.Exec(
		"INSERT INTO api_key_rotations (user_id, key_hash, expires_at, created_at) VALUES (?, ?, ?, ?)",
		uid, sha256Hex(oldKey), future, future,
	); err != nil {
		t.Fatalf("insert legacy rotation row: %v", err)
	}

	if u, err := getUserByAPIKey(oldKey); u != nil {
		t.Errorf("old key resolves through a legacy rotation row: %+v (err=%v)", u, err)
	}
}

// A key issued after an expiry was set must work on first use: RotateAPIKey
// resets users.key_expires_at, or the fresh key would inherit the old
// timestamp and be rejected by keyIsExpired on its very first lookup.
func TestRotationClearsStaleKeyExpiry(t *testing.T) {
	withTestDB(t)
	resetUserCacheForTest(t)

	const oldKey = "raw-expired-key"
	if err := createUser("rot-clear", oldKey, 10); err != nil {
		t.Fatalf("createUser: %v", err)
	}
	uid := testUserID(t, "rot-clear")

	past := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	if _, err := db.Exec("UPDATE users SET key_expires_at = ? WHERE id = ?", past, uid); err != nil {
		t.Fatalf("set key_expires_at: %v", err)
	}
	if u, _ := getUserByAPIKey(oldKey); u != nil {
		t.Fatalf("expired key still resolves: %+v", u)
	}

	newKey, err := RotateAPIKey(uid)
	if err != nil {
		t.Fatalf("RotateAPIKey: %v", err)
	}
	if u, err := getUserByAPIKey(newKey); err != nil || u == nil || u.ID != uid {
		t.Fatalf("fresh key rejected on first use = (%+v, %v)", u, err)
	}

	var expiresAt string
	if err := db.QueryRow("SELECT key_expires_at FROM users WHERE id = ?", uid).Scan(&expiresAt); err != nil {
		t.Fatalf("read key_expires_at: %v", err)
	}
	if expiresAt != "" {
		t.Errorf("key_expires_at = %q after rotation, want ''", expiresAt)
	}
}

// Rotating a user that does not exist is an error, not a key for nobody.
func TestRotateAPIKeyUnknownUser(t *testing.T) {
	withTestDB(t)
	if key, err := RotateAPIKey(999999); err == nil {
		t.Errorf("RotateAPIKey(unknown) = %q, nil; want an error", key)
	}
}
