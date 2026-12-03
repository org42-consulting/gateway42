package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
)

// KeyCipher encrypts API keys at rest so the admin console can read a
// client's current key back (to put it in a generated client config).
//
// The SHA-256 hash in users.api_key stays the only thing authentication
// looks at; the ciphertext is a second copy used for export alone. The
// secret lives outside the database (GW42_KEY_ENCRYPTION_KEY or a key file
// beside it), so a copied database file alone still yields no keys.
type KeyCipher struct {
	aead cipher.AEAD
}

// keyCipherPrefix versions the stored format, so a later change of cipher
// can tell old rows from new ones.
const keyCipherPrefix = "v1:"

// ErrKeyDecrypt means a stored key could not be decrypted: the secret
// changed since it was written, or the row is corrupt.
var ErrKeyDecrypt = errors.New("stored API key could not be decrypted (was the key encryption secret changed?)")

// NewKeyCipher derives an AES-256-GCM cipher from secret. Any non-empty
// secret works: it is hashed to 32 bytes, so a passphrase in an environment
// variable and 32 random bytes from a key file are both fine.
func NewKeyCipher(secret []byte) (*KeyCipher, error) {
	if len(secret) == 0 {
		return nil, errors.New("key encryption secret is empty")
	}
	k := sha256.Sum256(secret)
	block, err := aes.NewCipher(k[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &KeyCipher{aead: aead}, nil
}

// Encrypt returns "v1:" + base64(nonce || ciphertext) for plain.
func (c *KeyCipher) Encrypt(plain string) (string, error) {
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := c.aead.Seal(nonce, nonce, []byte(plain), nil)
	return keyCipherPrefix + base64.RawStdEncoding.EncodeToString(sealed), nil
}

// Decrypt reverses Encrypt. It returns ErrKeyDecrypt for anything that does
// not authenticate under this cipher's secret.
func (c *KeyCipher) Decrypt(enc string) (string, error) {
	rest, ok := strings.CutPrefix(enc, keyCipherPrefix)
	if !ok {
		return "", ErrKeyDecrypt
	}
	raw, err := base64.RawStdEncoding.DecodeString(rest)
	ns := c.aead.NonceSize()
	if err != nil || len(raw) < ns {
		return "", ErrKeyDecrypt
	}
	plain, err := c.aead.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", ErrKeyDecrypt
	}
	return string(plain), nil
}

// LoadOrCreateKeySecret reads the secret in path, or, when the file does not
// exist, writes 32 random bytes there (mode 0600) and returns them. Losing
// the file only means keys issued so far can no longer be exported; they keep
// authenticating, since that uses the hash.
func LoadOrCreateKeySecret(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		if len(b) == 0 {
			return nil, fmt.Errorf("key secret file %s is empty", path)
		}
		return b, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	// O_EXCL: if two processes race on first start, one loses and re-reads
	// the winner's secret instead of overwriting it.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return LoadOrCreateKeySecret(path)
	}
	if err != nil {
		return nil, err
	}
	if _, err := f.Write(secret); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return secret, nil
}
