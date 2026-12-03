package main

import (
	"gateway42/internal/wire"
)

// OpenAI-side helpers shared by the handlers. The translation to and from
// Ollama's native API that used to live here went with Ollama support; every
// engine now speaks OpenAI's wire format, which is relayed as sent.

// ─────────────────────────────── Error helpers ────────────────────────────────

// openaiError creates an OpenAI-compatible error response
func openaiError(message, errorType string) *wire.ErrorResponse {
	return &wire.ErrorResponse{Error: wire.APIError{Message: message, Type: errorType}}
}

// ─────────────────────────────── Helpers ──────────────────────────────────────

