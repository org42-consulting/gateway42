package main

import "gateway42/internal/reqlog"

// auditLogger is where the request log and the interaction (prompt and
// response) log rows go: the store in production, a capture in tests.
type auditLogger interface {
	LogInteraction(userID int, prompt, response interface{}, model string)
	InsertRequestLog(method, path, clientIP, userName string, status int, detail *reqlog.Detail)
}

// auditLog is set by main. Transitional: it becomes a field of the API server.
var auditLog auditLogger
