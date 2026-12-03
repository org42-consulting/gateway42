package auth

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestKeyCipherRoundTrip(t *testing.T) {
	c, err := NewKeyCipher([]byte("passphrase"))
	if err != nil {
		t.Fatal(err)
	}
	enc, err := c.Encrypt("hk_secret")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains([]byte(enc), []byte("hk_secret")) {
		t.Fatalf("ciphertext %q contains the plaintext", enc)
	}
	got, err := c.Decrypt(enc)
	if err != nil || got != "hk_secret" {
		t.Fatalf("Decrypt = %q, %v; want hk_secret", got, err)
	}
	// A fresh nonce per call: equal plaintexts must not give equal rows.
	if enc2, _ := c.Encrypt("hk_secret"); enc2 == enc {
		t.Error("two encryptions of one key are identical")
	}
}

func TestKeyCipherWrongSecretFails(t *testing.T) {
	a, _ := NewKeyCipher([]byte("one"))
	b, _ := NewKeyCipher([]byte("two"))
	enc, _ := a.Encrypt("hk_secret")
	if _, err := b.Decrypt(enc); err != ErrKeyDecrypt {
		t.Fatalf("Decrypt under another secret: err = %v, want ErrKeyDecrypt", err)
	}
	for _, bad := range []string{"", "v1:", "v1:!!!", "nope"} {
		if _, err := a.Decrypt(bad); err != ErrKeyDecrypt {
			t.Errorf("Decrypt(%q): err = %v, want ErrKeyDecrypt", bad, err)
		}
	}
}

func TestNewKeyCipherRejectsEmptySecret(t *testing.T) {
	if _, err := NewKeyCipher(nil); err == nil {
		t.Fatal("NewKeyCipher(nil) succeeded")
	}
}

func TestLoadOrCreateKeySecret(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api_key.secret")
	first, err := LoadOrCreateKeySecret(path)
	if err != nil || len(first) != 32 {
		t.Fatalf("create: %d bytes, %v", len(first), err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", fi.Mode().Perm())
	}
	again, err := LoadOrCreateKeySecret(path)
	if err != nil || !bytes.Equal(first, again) {
		t.Fatalf("second load returned a different secret (err %v)", err)
	}
}
