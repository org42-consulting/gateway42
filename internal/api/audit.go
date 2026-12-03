package api

import "gateway42/internal/reqlog"

// AuditLogger is where the request log and the interaction (prompt and
// response) log rows go: the store in production, a capture in tests.
type AuditLogger interface {
	LogInteraction(userID int, prompt, response interface{}, model string)
	InsertRequestLog(method, path, clientIP, userName string, status int, detail *reqlog.Detail)
}
