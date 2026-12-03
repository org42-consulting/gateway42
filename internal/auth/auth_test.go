package auth

import (
	"testing"
	"time"
)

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
		if got := KeyIsExpired(c.expiresAt); got != c.want {
			t.Errorf("%s: KeyIsExpired(%q) = %v, want %v", c.name, c.expiresAt, got, c.want)
		}
	}
}

func TestIsDefaultPassword(t *testing.T) {
	// The literal, not just the constant: the login handler and the docs pin
	// this exact string as the well-known default.
	if !IsDefaultPassword("admin123") {
		t.Error(`IsDefaultPassword("admin123") = false, want true`)
	}
	if !IsDefaultPassword(DefaultAdminPassword) {
		t.Errorf("IsDefaultPassword(%q) = false, want true", DefaultAdminPassword)
	}
	for _, other := range []string{"", "admin12", "admin1234", "Admin123", "password", "changeme"} {
		if IsDefaultPassword(other) {
			t.Errorf("IsDefaultPassword(%q) = true, want false", other)
		}
	}
}

func TestPasswordHashRoundTrip(t *testing.T) {
	h := HashPassword("S3cret-pass")
	if !VerifyPassword(h, "S3cret-pass") {
		t.Error("VerifyPassword rejects the password it was hashed from")
	}
	if VerifyPassword(h, "s3cret-pass") {
		t.Error("VerifyPassword accepts a different password")
	}
	if VerifyPassword("not-a-hash", "S3cret-pass") {
		t.Error("VerifyPassword accepts a malformed hash")
	}
}

func TestTruncateAtKeepsRunesWhole(t *testing.T) {
	// "é" is two bytes; a cut at 2 would split it, so the result backs off.
	if got := TruncateAt("aé", 2); got != "a" {
		t.Errorf("TruncateAt(%q, 2) = %q, want %q", "aé", got, "a")
	}
	if got := TruncateAt("short", 10); got != "short" {
		t.Errorf("TruncateAt under the limit = %q", got)
	}
}

func TestLooksHashed(t *testing.T) {
	if !LooksHashed(HashAPIKey("raw")) {
		t.Error("a HashAPIKey result does not look hashed")
	}
	if LooksHashed("raw-plaintext-key") {
		t.Error("a plaintext key looks hashed")
	}
}
