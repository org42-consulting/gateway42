package api

import "gateway42/internal/ratelimit"

// Per-user rate limiting. The limiter itself lives in internal/ratelimit; the
// Server holds one instance (Options.Limiter), and these are the admin actions
// that need to touch its in-memory state directly.

// DropUserLimiter removes a user's limiter (admin deleted the user or
// changed their rate limit).
func (srv *Server) DropUserLimiter(userID int) {
	srv.limiter.Forget(userID)
}

// ResetLimiters discards every in-memory bucket, so the next request from
// each user starts from a full burst allowance. Called by the admin "Reset
// System" action, whose label promises exactly that — before this existed the
// button only truncated a legacy table that nothing writes to, and live
// throttling survived the reset untouched.
//
// Note the trade-off: a client currently being throttled is immediately free
// to burst again, which is the point of a manual reset but also means it can
// be used to wave a misbehaving client through.
//
// The reset is an in-memory detail, so it goes through a type assertion: a
// substituted distributed backend would define its own reset semantics.
func (srv *Server) ResetLimiters() {
	if tb, ok := srv.limiter.(*ratelimit.TokenBucketLimiter); ok {
		tb.ResetAll()
	}
}

// SweepIdleLimiters evicts entries unused for IdleEvictAfter. It runs on the
// background ticker in main.go; like ResetLimiters it is an in-memory
// detail exposed through a type assertion.
func (srv *Server) SweepIdleLimiters() {
	if tb, ok := srv.limiter.(*ratelimit.TokenBucketLimiter); ok {
		tb.SweepIdle()
	}
}
