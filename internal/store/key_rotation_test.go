package store

import (
	"gateway42/internal/auth"
	"testing"
	"time"
)

// Tests for API key rotation: auth.KeyIsExpired, RotateAPIKey (users_auth.go) and
// the key lookup in UserByAPIKey (db.go). A new key is effective at once.

// testUserID reads a user's ID by name through the writer pool.
func testUserID(t *testing.T, name string) int {
	t.Helper()
	var id int
	if err := db.QueryRow("SELECT id FROM users WHERE name = ?", name).Scan(&id); err != nil {
		t.Fatalf("lookup user %q: %v", name, err)
	}
	return id
}

// A rotation is immediate: the old key stops resolving the moment it
// commits — even after a cached lookup — and the returned key is live.
func TestRotateAPIKeyIsEffectiveImmediately(t *testing.T) {
	withTestDB(t)

	const oldKey = "raw-old-key"
	if err := st.CreateUser("rot-now", oldKey, 10); err != nil {
		t.Fatalf("createUser: %v", err)
	}
	uid := testUserID(t, "rot-now")

	// This lookup also caches the user under the old key's hash.
	if u, err := st.UserByAPIKey(oldKey); err != nil || u == nil || u.ID != uid {
		t.Fatalf("pre-rotation lookup = (%+v, %v), want user %d", u, err, uid)
	}

	newKey, err := st.RotateAPIKey(uid)
	if err != nil {
		t.Fatalf("RotateAPIKey: %v", err)
	}
	if newKey == "" || newKey == oldKey {
		t.Fatalf("RotateAPIKey returned %q, want a fresh non-empty key", newKey)
	}

	if u, err := st.UserByAPIKey(oldKey); u != nil {
		t.Errorf("old key still resolves after rotation: %+v (err=%v)", u, err)
	}
	if u, err := st.UserByAPIKey(newKey); err != nil || u == nil || u.ID != uid {
		t.Errorf("new key = (%+v, %v), want user %d", u, err, uid)
	}
}

// A database that still holds an unexpired row from the old grace-period
// feature must not keep that old key alive: the table is no longer consulted.
func TestLegacyRotationRowIsIgnored(t *testing.T) {
	withTestDB(t)

	const oldKey = "raw-legacy-key"
	if err := st.CreateUser("rot-legacy", oldKey, 10); err != nil {
		t.Fatalf("createUser: %v", err)
	}
	uid := testUserID(t, "rot-legacy")
	if _, err := st.RotateAPIKey(uid); err != nil {
		t.Fatalf("RotateAPIKey: %v", err)
	}
	future := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)
	if _, err := db.Exec(
		"INSERT INTO api_key_rotations (user_id, key_hash, expires_at, created_at) VALUES (?, ?, ?, ?)",
		uid, auth.HashAPIKey(oldKey), future, future,
	); err != nil {
		t.Fatalf("insert legacy rotation row: %v", err)
	}

	if u, err := st.UserByAPIKey(oldKey); u != nil {
		t.Errorf("old key resolves through a legacy rotation row: %+v (err=%v)", u, err)
	}
}

// A key issued after an expiry was set must work on first use: RotateAPIKey
// resets users.key_expires_at, or the fresh key would inherit the old
// timestamp and be rejected by auth.KeyIsExpired on its very first lookup.
func TestRotationClearsStaleKeyExpiry(t *testing.T) {
	withTestDB(t)

	const oldKey = "raw-expired-key"
	if err := st.CreateUser("rot-clear", oldKey, 10); err != nil {
		t.Fatalf("createUser: %v", err)
	}
	uid := testUserID(t, "rot-clear")

	past := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	if _, err := db.Exec("UPDATE users SET key_expires_at = ? WHERE id = ?", past, uid); err != nil {
		t.Fatalf("set key_expires_at: %v", err)
	}
	if u, _ := st.UserByAPIKey(oldKey); u != nil {
		t.Fatalf("expired key still resolves: %+v", u)
	}

	newKey, err := st.RotateAPIKey(uid)
	if err != nil {
		t.Fatalf("RotateAPIKey: %v", err)
	}
	if u, err := st.UserByAPIKey(newKey); err != nil || u == nil || u.ID != uid {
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
	if key, err := st.RotateAPIKey(999999); err == nil {
		t.Errorf("st.RotateAPIKey(unknown) = %q, nil; want an error", key)
	}
}
