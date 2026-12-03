package store

import (
	"database/sql"
	"gateway42/internal/auth"
	"log/slog"
)

// RotateAPIKey replaces the user's API key with a new one, effective at once:
// users.api_key holds a single hash, so the old key stops resolving the
// moment the update commits. key_expires_at is cleared so the fresh key
// cannot inherit a stale expiry and be rejected on first use.
//
// The returned key is the new plaintext key — shown to the admin once and
// never stored (only its SHA-256 hash is, via auth.HashAPIKey, the same hashing
// used when keys are first created).
func (s *Store) RotateAPIKey(userID int) (newKey string, err error) {
	newPlain := auth.GenerateAPIKey()
	res, err := s.w.Exec(
		"UPDATE users SET api_key = ?, key_expires_at = '' WHERE id = ?",
		auth.HashAPIKey(newPlain), userID,
	)
	if err != nil {
		return "", err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return "", sql.ErrNoRows
	}
	// Drop cached lookups for this user: an entry cached under the old hash
	// would otherwise keep the old key working until the cache TTL.
	s.invalidateUser(userID)
	return newPlain, nil
}

// MustChangePassword returns true if the admin account still has the default
// password and hasn't changed it yet. The flag is set to 1 when the admin
// logs in with the default password ("admin123") or when ADMIN_PASSWORD is
// unset and the stored hash matches the default.
func (s *Store) MustChangePassword() bool {
	var flag int
	row := s.r.QueryRow("SELECT must_change_password FROM admin_user WHERE id = 1")
	if err := row.Scan(&flag); err != nil {
		return false
	}
	return flag == 1
}

// SetMustChangePassword updates the flag. Called on login (set to 1 if default
// password was used) and on successful password change (set to 0).
func (s *Store) SetMustChangePassword(mustChange bool) {
	val := 0
	if mustChange {
		val = 1
	}
	_, err := s.w.Exec("UPDATE admin_user SET must_change_password = ? WHERE id = 1", val)
	if err != nil {
		slog.Error("set must_change_password", "err", err)
	}
}

// truncateInput caps text at MaxMsgLen bytes, backing off to the previous rune
// boundary so the cut never lands mid-sequence. A byte-exact slice would leave
// a partial UTF-8 rune at the tail, which json.Marshal silently replaces with
// U+FFFD in the audit log rather than rejecting.
func (s *Store) truncate(text string) string {
	return auth.TruncateAt(text, s.opts.MaxMsgLen)
}
