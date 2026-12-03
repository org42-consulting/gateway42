package main

import (
	"database/sql"
	"gateway42/internal/auth"
	"log/slog"
	"sync"
	"time"
)

// ── API key rotation ──────────────────────────────────────────────────────────

// RotateAPIKey replaces the user's API key with a new one, effective at once:
// users.api_key holds a single hash, so the old key stops resolving the
// moment the update commits. key_expires_at is cleared so the fresh key
// cannot inherit a stale expiry and be rejected on first use.
//
// The returned key is the new plaintext key — shown to the admin once and
// never stored (only its SHA-256 hash is, via sha256Hex, the same hashing
// used when keys are first created).
func RotateAPIKey(userID int) (newKey string, err error) {
	newPlain := auth.GenerateAPIKey()
	res, err := db.Exec(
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
	invalidateUserCache(userID)
	return newPlain, nil
}

// ── Admin login throttle ──────────────────────────────────────────────────────

// A wrong admin password costs 260,000 PBKDF2 rounds, and the endpoint that
// checks it is the one place in the gateway reachable without a credential.
// Unthrottled, that is both the brute-force surface and a cheap way to spend
// every CPU cycle the host has — an attacker does not need to guess anything to
// make the gateway work as hard as it can.
//
// The guard counts *failed* authentications, so it never throttles a successful
// login, and it stops hashing the moment the count is reached: skipping the
// derive function is the point, not a side effect of it.
//
// Failures are counted since the last success rather than over a sliding time
// window, and there is no decay — a count that never saw a success persists
// until it locks. That is stricter than a windowed limiter would be, and it is
// the cheaper invariant to hold: the guard's job is to bound the derive
// function's cost, which needs no clock to do, and a single mistyped password
// a week is not going to spend five of them.
//
// Scope is global rather than per-client-address, deliberately. Identity here
// would come from clientIP, which prefers X-Forwarded-For — a header the README
// security model already rules out for rate-limit identity because it is
// client-supplied. Keying on it would let an attacker pick a fresh budget per
// request (defeating the limit) while also being able to lock a real admin out
// by naming their address. There is exactly one admin account, so a global
// budget costs nothing in precision that the spoofable key would have bought.
//
// The trade-off is that five deliberate failures can freeze the admin out for
// the lockout. That is the standard cost of throttling a single-account login,
// it self-heals, and it fits the documented scope: public internet traffic is
// expected to be "rate-limited / denied" here, not served.
const (
	loginMaxFailures = 5 // failures since the last success before the lockout engages
	loginBaseLockout = time.Minute
	loginMaxLockout  = 15 * time.Minute
)

type loginGuard struct {
	mu           sync.Mutex
	failures     int
	lockout      time.Duration // 0 until the first breach; doubles per breach after
	blockedUntil time.Time
}

// adminLogin is a pointer rather than a value so that swapping the guard — as a
// test does to isolate itself — reassigns an address instead of copying a mutex.
var adminLogin = &loginGuard{}

// allow reports whether an attempt may be authenticated now, and for how long
// to hold off when it may not. Callers must check this before hashing: the
// guard exists to make the expensive path rare, and verifying first would pay
// for the derive function on every rejected attempt anyway.
func (g *loginGuard) allow(now time.Time) (ok bool, retryAfter time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if now.Before(g.blockedUntil) {
		return false, g.blockedUntil.Sub(now)
	}
	return true, 0
}

// failed records a rejected attempt and returns the lockout it triggered, or 0
// if the allowance is not spent yet. The counter resets when a lockout starts,
// so extending a lockout costs a further full allowance of attempts — the
// doubling punishes persistence, not typos.
func (g *loginGuard) failed(now time.Time) (lockout time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failures++
	if g.failures < loginMaxFailures {
		return 0
	}
	switch {
	case g.lockout == 0:
		g.lockout = loginBaseLockout
	case g.lockout*2 <= loginMaxLockout:
		g.lockout *= 2
	default:
		g.lockout = loginMaxLockout
	}
	g.blockedUntil = now.Add(g.lockout)
	g.failures = 0
	return g.lockout
}

// succeeded clears the guard, so one correct password undoes any backlog of
// failures — a user who mistyped three times and then got in is not halfway to
// a lockout on their next visit.
func (g *loginGuard) succeeded() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failures = 0
	g.lockout = 0
	g.blockedUntil = time.Time{}
}

// ── Admin default-password flag ───────────────────────────────────────────────

// MustChangePassword returns true if the admin account still has the default
// password and hasn't changed it yet. The flag is set to 1 when the admin
// logs in with the default password ("admin123") or when ADMIN_PASSWORD is
// unset and the stored hash matches the default.
func mustChangePassword() bool {
	var flag int
	row := dbRead.QueryRow("SELECT must_change_password FROM admin_user WHERE id = 1")
	if err := row.Scan(&flag); err != nil {
		return false
	}
	return flag == 1
}

// SetMustChangePassword updates the flag. Called on login (set to 1 if default
// password was used) and on successful password change (set to 0).
func SetMustChangePassword(mustChange bool) {
	val := 0
	if mustChange {
		val = 1
	}
	_, err := db.Exec("UPDATE admin_user SET must_change_password = ? WHERE id = 1", val)
	if err != nil {
		slog.Error("set must_change_password", "err", err)
	}
}

// truncateInput caps text at MaxMsgLen bytes, backing off to the previous rune
// boundary so the cut never lands mid-sequence. A byte-exact slice would leave
// a partial UTF-8 rune at the tail, which json.Marshal silently replaces with
// U+FFFD in the audit log rather than rejecting.
func truncateInput(text string) string {
	return auth.TruncateAt(text, cfg.MaxMsgLen)
}

// truncateEngineInput caps the text of a message sent to an engine at
// MaxInputLen bytes, on a rune boundary; MaxInputLen <= 0 (the default) sends
// it whole. This used to be truncateInput — the audit log's limit — so every
// message over 256 KB reached the model cut short without a word: a large
// tool result or pasted document silently lost its tail. What reaches the
// model is now bounded only by GW42_MAX_REQUEST_BYTES unless an operator
// sets a per-message limit on purpose.
func truncateEngineInput(text string) string {
	if cfg.MaxInputLen <= 0 {
		return text
	}
	return auth.TruncateAt(text, cfg.MaxInputLen)
}

