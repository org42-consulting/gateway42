package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"gateway42/internal/auth"
)

// withKeyCipherDB is withTestDB with API key encryption on.
func withKeyCipherDB(t *testing.T) *auth.KeyCipher {
	t.Helper()
	c, err := auth.NewKeyCipher([]byte("test-secret"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(Options{DBPath: filepath.Join(t.TempDir(), "gateway.db"), MaxMsgLen: 262144, KeyCipher: c})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	st, db, dbRead = s, s.w, s.r
	t.Cleanup(func() {
		_ = s.Close()
		st, db, dbRead = nil, nil, nil
	})
	return c
}

func TestStoredAPIKeyFollowsCreateAndRotate(t *testing.T) {
	withKeyCipherDB(t)
	if err := st.CreateUser("agent", "hk_first", 10); err != nil {
		t.Fatal(err)
	}
	u, _ := st.UserByAPIKey("hk_first")
	if u == nil || !u.HasStoredKey {
		t.Fatalf("new user: HasStoredKey false: %+v", u)
	}
	if got, err := st.StoredAPIKey(u.ID); err != nil || got != "hk_first" {
		t.Fatalf("StoredAPIKey = %q, %v; want hk_first", got, err)
	}
	// The column holds ciphertext, never the key itself.
	var enc string
	if err := dbRead.QueryRow("SELECT api_key_enc FROM users WHERE id=?", u.ID).Scan(&enc); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(enc, "hk_first") {
		t.Fatalf("api_key_enc holds the plaintext: %q", enc)
	}

	newKey, err := st.RotateAPIKey(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := st.StoredAPIKey(u.ID); err != nil || got != newKey {
		t.Fatalf("after rotation StoredAPIKey = %q, %v; want the new key", got, err)
	}
}

func TestStoredAPIKeyWithoutCipher(t *testing.T) {
	withTestDB(t)
	if err := st.CreateUser("agent", "hk_first", 10); err != nil {
		t.Fatal(err)
	}
	u, _ := st.UserByAPIKey("hk_first")
	if u == nil || u.HasStoredKey {
		t.Fatalf("no cipher: HasStoredKey should be false: %+v", u)
	}
	if _, err := st.StoredAPIKey(u.ID); !errors.Is(err, ErrNoStoredKey) {
		t.Fatalf("err = %v, want ErrNoStoredKey", err)
	}
}

// A key issued before the column existed (api_key_enc = ”) reads as
// ErrNoStoredKey even with a cipher, and a rotation fixes it.
func TestStoredAPIKeyLegacyRow(t *testing.T) {
	withKeyCipherDB(t)
	if err := st.CreateUser("old", "hk_old", 10); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE users SET api_key_enc='' WHERE name='old'"); err != nil {
		t.Fatal(err)
	}
	st.invalidateUser(1)
	if _, err := st.StoredAPIKey(1); !errors.Is(err, ErrNoStoredKey) {
		t.Fatalf("legacy row: err = %v, want ErrNoStoredKey", err)
	}
	if _, err := st.RotateAPIKey(1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.StoredAPIKey(1); err != nil {
		t.Fatalf("after rotation: %v", err)
	}
}

// Under another secret the stored key fails loudly instead of returning junk.
func TestStoredAPIKeyWrongSecret(t *testing.T) {
	withKeyCipherDB(t)
	if err := st.CreateUser("agent", "hk_first", 10); err != nil {
		t.Fatal(err)
	}
	other, _ := auth.NewKeyCipher([]byte("another-secret"))
	st.opts.KeyCipher = other
	if _, err := st.StoredAPIKey(1); !errors.Is(err, auth.ErrKeyDecrypt) {
		t.Fatalf("err = %v, want auth.ErrKeyDecrypt", err)
	}
}
