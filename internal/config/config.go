// Package config reads Gateway42's settings from the environment.
//
// It is a leaf package: Load is called once by main, and the resulting Config
// is handed to every component that needs a setting. Nothing reads the
// environment after startup except GW42_DEV_DIR (see internal/web).
package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// DefaultMaxRequestBytes is the default API request body limit. It matches the
// Anthropic API's own 32 MB request limit, the size Claude Desktop, Cowork and
// Claude Code are built to stay under.
const DefaultMaxRequestBytes = 32 << 20

// Config holds the application configuration.
type Config struct {
	DBPath        string
	AdminPassword string
	DefaultRL     int
	SessionTTL    int
	MaxMsgLen     int
	// MaxInputLen caps the text of each message sent to an engine, in bytes;
	// 0 (the default) means no per-message cap. Separate from MaxMsgLen,
	// which bounds what the audit log stores. See auth.TruncateAt and the API
	// server's truncateEngineInput.
	MaxInputLen int
	// FetchImageURLs lets the gateway download http(s) images for engines
	// that only take inline images (oMLX). See internal/api/remote_images.go.
	FetchImageURLs bool
	// UpstreamTimeoutSec bounds a single non-streaming engine call, in
	// seconds. See engine.Registry.UpstreamChatTimeout.
	UpstreamTimeoutSec int
	// MCPMode is GW42_MCP: "off" disables backend MCP support (the relayed
	// /v1/mcp endpoints and the execution of backend MCP tool calls).
	MCPMode string
	// MCPMaxRounds bounds how many rounds of backend MCP tool calls one
	// request may execute (GW42_MCP_MAX_ROUNDS, default 8).
	MCPMaxRounds int
	// MaxRequestBytes bounds an API request body. It is its own setting, not
	// a multiple of MaxMsgLen: a Claude Desktop / Cowork / Claude Code request
	// carries the whole conversation — tool definitions, every earlier turn
	// and base64 screenshots — so a long session outgrows any per-message
	// figure, and the old 8 × MaxMsgLen (2 MiB) answered 413 well inside the
	// model's context window. The default matches the Anthropic API's own
	// 32 MB request limit, the size these clients are built to stay under.
	MaxRequestBytes int
	LogLevel        string
	LogFile         string
	Port            string
	// TLSEnabled serves HTTPS and plain HTTP on the same port (GW42_TLS,
	// default on; "off" serves plain HTTP only). The certificate comes from
	// TLSCert/TLSKey when both are set, otherwise from the box's own CA or an
	// organisation certificate managed in the dashboard (see internal/boxtls).
	TLSEnabled bool
	// TLSCert and TLSKey (TLS_CERT, TLS_KEY) name an operator-managed
	// certificate that overrides the dashboard's choice.
	TLSCert string
	TLSKey  string
	// TLSDir (GW42_TLS_DIR) holds the box CA and the managed certificates.
	// Defaults to "tls" beside the database directory: ~/.gateway42/tls for
	// an install.sh service.
	TLSDir              string
	UpstreamConcurrency int

	// LogRetentionDays bounds how long rows stay in the logs and request_logs
	// tables. Interaction logs hold full prompts and responses (up to
	// MaxMsgLen each), so an unbounded table grows with traffic and holds
	// user content indefinitely. 0 disables pruning.
	LogRetentionDays int

	// MonitorIntervalSec is how often the monitor reads the engines and the Mac
	// (GW42_MONITOR_INTERVAL, seconds, at least 5); MonitorRetentionDays how
	// long its samples are kept (GW42_MONITOR_RETENTION_DAYS; 0 keeps them).
	MonitorIntervalSec   int
	MonitorRetentionDays int

	// MetricsToken, when set, lets a scraper read /metrics with
	// "Authorization: Bearer <token>". Without it /metrics needs an admin
	// session cookie, which Prometheus cannot present.
	MetricsToken string

	// SessionKey, when set, derives the cookie store's hash and block keys
	// from it, so admin sessions survive a restart. Unset keeps the previous
	// behaviour: random keys, every session invalidated on restart — which
	// is the safer default, since a forgotten key is also an unrotated one.
	SessionKey string

	// KeyEncryptionKey (GW42_KEY_ENCRYPTION_KEY) is the secret that encrypts
	// stored API keys, so the console can read a client's key back for a
	// generated client config. Unset, main uses a random secret kept in
	// api_key.secret beside the database (see auth.LoadOrCreateKeySecret).
	KeyEncryptionKey string

	// TrustedProxies, when non-empty, bounds which hops may assert a caller's
	// identity through X-Forwarded-For: httpx.ClientIP then walks the chain
	// from the closest hop outward and returns the first entry not in this
	// set. Empty keeps the legacy behaviour (first XFF entry wins). Log
	// accuracy only — the client IP is never an authorization input.
	TrustedProxies []string
}

// TLS reports whether the server serves HTTPS (alongside plain HTTP).
func (c Config) TLS() bool { return c.TLSEnabled }

// defaultTLSDir is "tls" beside the database's directory: db/gateway.db
// gives tls, ~/.gateway42/db/gateway.db gives ~/.gateway42/tls.
func defaultTLSDir(dbPath string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(dbPath)), "tls")
}

// getEnv retrieves an environment variable or returns a fallback value
func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// getEnvInt retrieves an integer environment variable or returns a fallback value
func getEnvInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if i, err := strconv.Atoi(v); err == nil {
			return i
		}
	}
	return fallback
}

// Load reads the application configuration from environment variables.
func Load() Config {
	// TRUSTED_PROXIES is a comma-separated list of CIDRs or IPs. Split and
	// trim here, once, at load: the point of use (the client-IP resolver) is
	// on the request path, and a raw env value is exactly what should be
	// normalised before it is consulted.
	var trustedProxies []string
	if raw := getEnv("TRUSTED_PROXIES", ""); raw != "" {
		for _, p := range strings.Split(raw, ",") {
			if p = strings.TrimSpace(p); p != "" {
				trustedProxies = append(trustedProxies, p)
			}
		}
	}
	cfg := Config{
		DBPath:               getEnv("GW42_DB_PATH", "./db/gateway.db"),
		AdminPassword:        getEnv("ADMIN_PASSWORD", ""),
		DefaultRL:            getEnvInt("DEFAULT_RATE_LIMIT", 10),
		SessionTTL:           getEnvInt("SESSION_TIMEOUT", 3600),
		MaxMsgLen:            getEnvInt("MAX_MESSAGE_LENGTH", 262144), // ~256KB
		MaxInputLen:          getEnvInt("GW42_MAX_INPUT_LENGTH", 0),
		FetchImageURLs:       getEnv("GW42_FETCH_IMAGE_URLS", "true") != "false",
		UpstreamTimeoutSec:   getEnvInt("GW42_UPSTREAM_TIMEOUT", 600),
		MCPMode:              strings.ToLower(getEnv("GW42_MCP", "on")),
		MCPMaxRounds:         getEnvInt("GW42_MCP_MAX_ROUNDS", 8),
		MaxRequestBytes:      getEnvInt("GW42_MAX_REQUEST_BYTES", DefaultMaxRequestBytes),
		LogLevel:             getEnv("LOG_LEVEL", "INFO"),
		LogFile:              getEnv("LOG_FILE", "./logs/gateway.log"),
		Port:                 getEnv("PORT", "4200"),
		TLSCert:              getEnv("TLS_CERT", ""),
		TLSKey:               getEnv("TLS_KEY", ""),
		TLSEnabled:           !strings.EqualFold(getEnv("GW42_TLS", "on"), "off"),
		UpstreamConcurrency:  getEnvInt("GW42_UPSTREAM_CONCURRENCY", 8),
		LogRetentionDays:     getEnvInt("GW42_LOG_RETENTION_DAYS", 30),
		MonitorIntervalSec:   max(getEnvInt("GW42_MONITOR_INTERVAL", 15), 5),
		MonitorRetentionDays: getEnvInt("GW42_MONITOR_RETENTION_DAYS", 7),
		MetricsToken:         getEnv("GW42_METRICS_TOKEN", ""),
		SessionKey:           getEnv("GW42_SESSION_KEY", ""),
		KeyEncryptionKey:     getEnv("GW42_KEY_ENCRYPTION_KEY", ""),
		TrustedProxies:       trustedProxies,
	}
	cfg.TLSDir = getEnv("GW42_TLS_DIR", defaultTLSDir(cfg.DBPath))
	return cfg
}
