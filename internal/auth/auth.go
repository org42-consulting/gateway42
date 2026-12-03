// Package auth holds Gateway42's credential primitives: admin password
// hashing, API key generation and hashing, key expiry, and input validation.
//
// Every function here is pure (or reads only crypto/rand and the clock), so
// the store, the admin console and the API server can share them without
// sharing any state.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	gocrypto "golang.org/x/crypto/pbkdf2"
)

// HashPassword creates a Werkzeug-compatible pbkdf2:sha256 hash.
func HashPassword(password string) string {
	saltBytes := make([]byte, 16)
	rand.Read(saltBytes)
	salt := hex.EncodeToString(saltBytes)
	iterations := 260000
	dk := gocrypto.Key([]byte(password), []byte(salt), iterations, 32, sha256.New)
	hash := hex.EncodeToString(dk)
	return fmt.Sprintf("pbkdf2:sha256:%d$%s$%s", iterations, salt, hash)
}

// VerifyPassword checks a Werkzeug pbkdf2:sha256 hash.
func VerifyPassword(hashStr, password string) bool {
	parts := strings.SplitN(hashStr, "$", 3)
	if len(parts) != 3 {
		return false
	}
	methodParts := strings.Split(parts[0], ":")
	if len(methodParts) < 3 || methodParts[0] != "pbkdf2" || methodParts[1] != "sha256" {
		return false
	}
	iterations, err := strconv.Atoi(methodParts[2])
	if err != nil || iterations <= 0 {
		return false
	}
	dk := gocrypto.Key([]byte(password), []byte(parts[1]), iterations, 32, sha256.New)
	computed := hex.EncodeToString(dk)
	return subtle.ConstantTimeCompare([]byte(computed), []byte(parts[2])) == 1
}

// GenerateAPIKey returns a URL-safe random API key (~27 chars).
func GenerateAPIKey() string {
	b := make([]byte, 20)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// HashAPIKey returns the hex-encoded SHA-256 of a raw API key: the form keys
// are stored and looked up in. Only the hash is ever written to the database.
func HashAPIKey(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// LooksHashed reports whether s looks like a 64-char lower-hex SHA-256, which
// is how the schema migration tells a stored key hash from a legacy plaintext
// key.
func LooksHashed(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		isDigit := c >= '0' && c <= '9'
		isLowerHex := c >= 'a' && c <= 'f'
		if !isDigit && !isLowerHex {
			return false
		}
	}
	return true
}

// KeyIsExpired checks whether a user's API key is past its expiry. An empty
// key_expires_at means the key has no expiry (normal case). A non-empty value
// is an RFC 3339 timestamp; if now is past it, the key is dead even if the
// row still exists.
func KeyIsExpired(expiresAt string) bool {
	if expiresAt == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, expiresAt)
	if err != nil {
		// Unparseable timestamp: treat as expired (fail closed).
		return true
	}
	return time.Now().After(t)
}

// DefaultAdminPassword is the well-known password a fresh database's admin
// account gets when ADMIN_PASSWORD is unset.
const DefaultAdminPassword = "admin123"

// IsDefaultPassword reports whether password is the well-known default. Used
// at login to decide whether to set the must_change_password flag.
func IsDefaultPassword(password string) bool {
	return password == DefaultAdminPassword
}

// ValidateName reports whether a client name is acceptable: 1–100 characters
// after trimming.
func ValidateName(name string) bool {
	n := strings.TrimSpace(name)
	return len(n) >= 1 && len(n) <= 100
}

// ValidatePassword checks password complexity using unicode categories instead of regexes.
func ValidatePassword(password string) (bool, string) {
	if len(password) < 8 {
		return false, "Password must be at least 8 characters"
	}
	if strings.IndexFunc(password, unicode.IsUpper) < 0 {
		return false, "Password must contain at least one uppercase letter"
	}
	if strings.IndexFunc(password, unicode.IsLower) < 0 {
		return false, "Password must contain at least one lowercase letter"
	}
	if strings.IndexFunc(password, unicode.IsDigit) < 0 {
		return false, "Password must contain at least one digit"
	}
	return true, ""
}

// TruncateAt caps text at limit bytes, backing off to the previous rune
// boundary so the cut never lands mid-sequence. A byte-exact slice would leave
// a partial UTF-8 rune at the tail, which json.Marshal silently replaces with
// U+FFFD rather than rejecting.
func TruncateAt(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}
