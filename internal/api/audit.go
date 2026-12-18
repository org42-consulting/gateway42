package api

import (
	"gateway42/internal/reqlog"
	"time"
)

// AuditLogger is where the request log and the interaction (prompt and
// response) log rows go: the store in production, a capture in tests.
type AuditLogger interface {
	LogInteraction(userID int, prompt, response interface{}, model string)
	InsertRequestLog(method, path, clientIP, userName string, status int, detail *reqlog.Detail)
	// CountRateLimited records a request the rate limit turned away: it never
	// reaches the request log, so the Usage page counts it from here.
	CountRateLimited(client string, at time.Time)
}
