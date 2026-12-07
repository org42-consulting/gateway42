package store

// User represents a user in the system
type User struct {
	ID        int
	Name      string
	APIKey    string
	Status    string
	RateLimit int
	CreatedAt string
	// KeyExpiresAt is an optional expiry for the current key
	// (RFC3339 UTC, "" = no expiry). UserByAPIKey checks it on every lookup
	// via auth.KeyIsExpired, so it has to reach the handlers in the struct, not
	// just be scanned into a throwaway row.
	KeyExpiresAt string
	// MCPEnabled lets this key use the backend's MCP tools (internal/api
	// mcp.go). Off by default; an admin turns it on under Registered clients.
	MCPEnabled bool
	// HasStoredKey reports that an encrypted copy of the current key is kept
	// (users.api_key_enc), so StoredAPIKey can return it. False for keys
	// issued before the column existed or while no KeyCipher was configured.
	HasStoredKey bool
}

// LogRow represents a log entry for system logs
type LogRow struct {
	ID       int
	Name     string
	Model    string
	Prompt   string
	Response string
	TS       string
}

// UserLogRow represents a log entry for user-specific logs
type UserLogRow struct {
	ID       int
	Model    string
	Prompt   string
	Response string
	TS       string
}

// RequestLogRow represents a row in the HTTP request log
type RequestLogRow struct {
	ID             int    `json:"ID"`
	TS             string `json:"TS"`
	Method         string `json:"Method"`
	Path           string `json:"Path"`
	ClientIP       string `json:"ClientIP"`
	UserName       string `json:"Name"`
	StatusCode     int    `json:"Status"`
	RequestID      string `json:"RequestID"`
	ModelRequested string `json:"ModelRequested"`
	ModelServed    string `json:"ModelServed"`
	EngineName     string `json:"EngineName"`
	EngineType     string `json:"EngineType"`
	Streamed       int    `json:"Streamed"`
	TTFTMs         int    `json:"TTFTMs"`
	DurationMs     int    `json:"DurationMs"`
	InTokens       int    `json:"InTokens"`
	OutTokens      int    `json:"OutTokens"`
	StopReason     string `json:"StopReason"`
	Outcome        string `json:"Outcome"`
	UpstreamError  string `json:"UpstreamError"`
	UserAgent      string `json:"UserAgent"`
}
