package store

// The Usage page's reads over request_logs. Everything the page shows is built
// from one hourly aggregate per view (UsageHours), so a 30-day page is one scan
// of the ts index, not one scan per figure; speed needs the single requests
// (SpeedSamples), since a percentile cannot be summed.

import (
	"database/sql"
	"strings"
	"time"
)

// UsagePaths are the /v1 paths that do model work. The Usage page counts only
// these: /v1/models, /v1/whoami, token counting and MCP calls are bookkeeping,
// and counting them would make a client that polls the model list look busy.
var UsagePaths = []string{"/v1/chat/completions", "/v1/messages", "/v1/completions", "/v1/responses",
	"/v1/embeddings", "/v1/images/generations", "/v1/audio/speech", "/v1/audio/transcriptions",
	"/v1/audio/translations", "/v1/moderations"}

// TokenPaths are the UsagePaths whose answers carry token counts: an answer on
// one of these without counts is unreported usage, not free usage.
var TokenPaths = []string{"/v1/chat/completions", "/v1/messages", "/v1/completions", "/v1/responses", "/v1/embeddings"}

// ChatPaths are the paths that generate text, the only ones speed means
// anything for.
var ChatPaths = []string{"/v1/chat/completions", "/v1/messages", "/v1/completions", "/v1/responses"}

// RenderPath is where images are made.
const RenderPath = "/v1/images/generations"

// UsageHour is one UTC hour of traffic for one client, model and engine.
type UsageHour struct {
	Hour                  time.Time // UTC, start of the hour
	Client, Model, Engine string    // Model: served, else requested, else "(unknown)"
	Requests, Renders     int
	InTokens, OutTokens   int64
	Unreported            int // answered (status < 400) on a TokenPath, both counts 0
	// Every request is exactly one of these (see usageOutcome).
	Completed, CutShort, Failed, RefusedQuota, Rejected int
}

// UsageScope narrows a read to one client, model or engine; "" is every one.
type UsageScope struct{ Client, Model, Engine string }

// SpeedSample is one completed text request's timing.
type SpeedSample struct {
	Model                         string
	TTFTMs, DurationMs, OutTokens int
	Streamed                      bool
}

// usageModel is the model a row is counted under, the same expression
// UsageByClient groups by. The requested name of a request refused before an
// engine was picked is left out: it is only what the client typed, and every
// typo would become a model of its own.
const usageModel = `COALESCE(NULLIF(model_served,''),
	CASE WHEN engine_name = '' AND status_code >= 400 THEN NULL ELSE NULLIF(model_requested,'') END, '(unknown)')`

// usageOutcome sorts a row into one outcome; the first rule that matches wins.
// An engine's own failure always carries upstream_error (an engine 429
// included), and a request refused by the rate limit never reaches this table
// (the limiter answers before the request log runs), so a 429 without an
// upstream error is the daily quota.
const usageOutcome = `CASE
	WHEN upstream_error <> '' OR status_code >= 500 THEN 'failed'
	WHEN status_code = 429 THEN 'quota'
	WHEN status_code >= 400 THEN 'rejected'
	WHEN outcome <> '' THEN 'cutshort'
	ELSE 'completed' END`

// sqlList renders a fixed list of paths as a quoted SQL list. The values are
// this package's constants, never input.
func sqlList(paths []string) string {
	return "('" + strings.Join(paths, "','") + "')"
}

// UsageHours aggregates request_logs in [from, to) per UTC hour, client, model
// and engine, over UsagePaths only.
func (s *Store) UsageHours(from, to time.Time) ([]UsageHour, error) {
	rows, err := s.r.Query(`SELECT h, user_name, model, engine_name,
			COUNT(*), SUM(path = '`+RenderPath+`'), SUM(in_tokens), SUM(out_tokens),
			SUM(status_code < 400 AND in_tokens = 0 AND out_tokens = 0 AND path IN `+sqlList(TokenPaths)+`),
			SUM(o = 'completed'), SUM(o = 'cutshort'), SUM(o = 'failed'), SUM(o = 'quota'), SUM(o = 'rejected')
		FROM (SELECT substr(ts, 1, 13) AS h, user_name, `+usageModel+` AS model, engine_name, path,
				status_code, in_tokens, out_tokens, `+usageOutcome+` AS o
			FROM request_logs
			WHERE ts >= ? AND ts < ? AND path IN `+sqlList(UsagePaths)+`)
		GROUP BY h, user_name, model, engine_name
		ORDER BY h, user_name, model, engine_name`,
		from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UsageHour
	for rows.Next() {
		var u UsageHour
		var h string
		if err := rows.Scan(&h, &u.Client, &u.Model, &u.Engine, &u.Requests, &u.Renders, &u.InTokens,
			&u.OutTokens, &u.Unreported, &u.Completed, &u.CutShort, &u.Failed, &u.RefusedQuota, &u.Rejected); err != nil {
			return nil, err
		}
		if u.Hour, err = time.Parse("2006-01-02T15", h); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// SpeedSamples returns the completed requests on ChatPaths in [from, to)
// within scope, for percentiles of time to first token, speed and duration.
func (s *Store) SpeedSamples(from, to time.Time, scope UsageScope) ([]SpeedSample, error) {
	q := `SELECT ` + usageModel + `, ttft_ms, duration_ms, out_tokens, streamed
		FROM request_logs
		WHERE ts >= ? AND ts < ? AND path IN ` + sqlList(ChatPaths) + `
		  AND status_code < 400 AND outcome = '' AND upstream_error = ''`
	args := []any{from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339)}
	if scope.Client != "" {
		q += ` AND user_name = ?`
		args = append(args, scope.Client)
	}
	if scope.Model != "" {
		q += ` AND ` + usageModel + ` = ?`
		args = append(args, scope.Model)
	}
	if scope.Engine != "" {
		q += ` AND engine_name = ?`
		args = append(args, scope.Engine)
	}
	rows, err := s.r.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SpeedSample
	for rows.Next() {
		var p SpeedSample
		if err := rows.Scan(&p.Model, &p.TTFTMs, &p.DurationMs, &p.OutTokens, &p.Streamed); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// OldestRequestLog is the time of the oldest row; false when the log is empty.
// The Usage page compares with an earlier period only when the log reaches
// back to its start.
func (s *Store) OldestRequestLog() (time.Time, bool, error) {
	var ts sql.NullString
	if err := s.r.QueryRow(`SELECT MIN(ts) FROM request_logs`).Scan(&ts); err != nil {
		return time.Time{}, false, err
	}
	if !ts.Valid {
		return time.Time{}, false, nil
	}
	at, err := time.Parse(time.RFC3339, ts.String)
	if err != nil {
		return time.Time{}, false, err
	}
	return at, true, nil
}
