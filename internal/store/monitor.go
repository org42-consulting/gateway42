package store

import (
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"
)

// The monitor's history: one host row and one row per engine each tick, and
// the alert timeline. Times are unix seconds. A reading the monitor could not
// take arrives negative (or "") and is stored as NULL, so the charts break
// there and the page says "not available" instead of drawing a zero.

// HostSample is one reading of the Mac.
type HostSample struct {
	At                                     time.Time
	CPUPct, GPUPct                         float64 // negative = unknown
	MemUsed, MemTotal, DiskUsed, DiskTotal int64   // negative = unknown
	Thermal                                string  // "" = unknown
}

// EngineSample is one reading of one engine.
type EngineSample struct {
	At                  time.Time
	EngineID            int
	State               string // "running", "down", "auth", "stopped", "starting"; "" = unknown
	Active, Waiting     int    // negative = unknown
	TotalRequests       int64  // negative = unknown
	MemUsed, MemCeiling int64  // negative = unknown
	Pressure            string // "" = unknown
}

// AlertEvent is one occurrence of an alert, from the tick it fired to the
// tick it ended. An event keeps its key, so a rise from warning to critical
// is the same event with a new Severity and Peak.
type AlertEvent struct {
	ID                   int64
	Key, Subject         string
	Severity, Peak       string // "info", "warning", "critical"
	Text                 string
	StartedAt, ClearedAt time.Time // ClearedAt zero = open
	Ended                string    // "" while open
}

// How an event ended.
const (
	EndedCleared        = "cleared"
	EndedGatewayStopped = "gateway42-stopped"
	EndedEngineRemoved  = "engine-removed"
)

// AlertDiff is one tick's change to the timeline. Updated and Closed are
// matched by ID; Updated writes Severity, Peak and Text, Closed writes
// ClearedAt and Ended. An Opened event may arrive already closed (a gap).
type AlertDiff struct{ Opened, Updated, Closed []AlertEvent }

// Empty reports a diff with nothing in it.
func (d AlertDiff) Empty() bool {
	return len(d.Opened) == 0 && len(d.Updated) == 0 && len(d.Closed) == 0
}

// AlertQuery selects events that started or ended in [From, To].
type AlertQuery struct {
	From, To          time.Time // To zero = no upper bound
	Subject, Severity string    // "" = any; Severity matches the event's peak
	Limit             int       // 0 = no limit
}

// HostPoint is one chart bucket of host readings; -1 = nothing known in it.
type HostPoint struct {
	At                              time.Time
	CPUPct, GPUPct, MemPct, DiskPct float64
}

// EnginePoint is one chart bucket of an engine's readings; -1 = unknown.
type EnginePoint struct {
	At                  time.Time
	Active              float64
	MemUsed, MemCeiling int64
	UpShare             float64 // share of known readings that were "running"
}

// SpeedPoint is one chart bucket of generation speed from the request log.
type SpeedPoint struct {
	At       time.Time
	OutTPS   float64
	Requests int
}

// DayCounts is what the request log says about a period.
type DayCounts struct {
	Requests, Tokens, Renders int64
	RendersEver               bool // any image request in the whole log
}

// imagesPath is how renders are counted: every image goes through it.
const imagesPath = "/v1/images/generations"

func nullFloat(v float64) any {
	if v < 0 || math.IsNaN(v) {
		return nil
	}
	return v
}

func nullInt(v int64) any {
	if v < 0 {
		return nil
	}
	return v
}

func nullText(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func unixOrNull(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.Unix()
}

// AddTimelineNote adds a line to the timeline: an info event that starts and
// ends at once.
func (s *Store) AddTimelineNote(key, subject, text string, at time.Time) error {
	return s.SaveTick(nil, nil, AlertDiff{Opened: []AlertEvent{{Key: key, Subject: subject, Severity: "info",
		Peak: "info", Text: text, StartedAt: at, ClearedAt: at, Ended: EndedCleared}}})
}

// SaveTick writes one tick in a single transaction: the samples, then the
// opened, updated and closed events. An Updated or Closed event that matches
// no open row is an error, and nothing of the tick is kept.
func (s *Store) SaveTick(h *HostSample, es []EngineSample, d AlertDiff) error {
	tx, err := s.w.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if h != nil {
		if _, err := tx.Exec(`INSERT INTO host_samples(ts, cpu_pct, gpu_pct, mem_used, mem_total,
			disk_used, disk_total, thermal) VALUES (?,?,?,?,?,?,?,?)`,
			h.At.Unix(), nullFloat(h.CPUPct), nullFloat(h.GPUPct), nullInt(h.MemUsed), nullInt(h.MemTotal),
			nullInt(h.DiskUsed), nullInt(h.DiskTotal), nullText(h.Thermal)); err != nil {
			return fmt.Errorf("host sample: %w", err)
		}
	}
	for _, e := range es {
		if _, err := tx.Exec(`INSERT INTO engine_samples(ts, engine_id, state, active, waiting,
			total_requests, mem_used, mem_ceiling, pressure) VALUES (?,?,?,?,?,?,?,?,?)`,
			e.At.Unix(), e.EngineID, nullText(e.State), nullInt(int64(e.Active)), nullInt(int64(e.Waiting)),
			nullInt(e.TotalRequests), nullInt(e.MemUsed), nullInt(e.MemCeiling), nullText(e.Pressure)); err != nil {
			return fmt.Errorf("engine sample: %w", err)
		}
	}
	for _, e := range d.Opened {
		if _, err := tx.Exec(`INSERT INTO alert_events(key, subject, severity, peak, text, started_at,
			cleared_at, ended) VALUES (?,?,?,?,?,?,?,?)`,
			e.Key, e.Subject, e.Severity, e.Peak, e.Text, e.StartedAt.Unix(), unixOrNull(e.ClearedAt), e.Ended); err != nil {
			return fmt.Errorf("open event %s/%s: %w", e.Key, e.Subject, err)
		}
	}
	for _, e := range d.Updated {
		if err := execOne(tx, `UPDATE alert_events SET severity = ?, peak = ?, text = ?
			WHERE id = ? AND cleared_at IS NULL`, e.Severity, e.Peak, e.Text, e.ID); err != nil {
			return fmt.Errorf("update event %d: %w", e.ID, err)
		}
	}
	for _, e := range d.Closed {
		if err := execOne(tx, `UPDATE alert_events SET cleared_at = ?, ended = ?
			WHERE id = ? AND cleared_at IS NULL`, e.ClearedAt.Unix(), e.Ended, e.ID); err != nil {
			return fmt.Errorf("close event %d: %w", e.ID, err)
		}
	}
	return tx.Commit()
}

// execOne runs a statement that must change exactly one row.
func execOne(tx *sql.Tx, query string, args ...any) error {
	res, err := tx.Exec(query, args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("no open event with that id")
	}
	return nil
}

// LastSampleAt is the time of the newest sample, host or engine; false when
// there is none.
func (s *Store) LastSampleAt() (time.Time, bool, error) {
	var ts sql.NullInt64
	err := s.r.QueryRow(`SELECT MAX(ts) FROM (
		SELECT MAX(ts) AS ts FROM host_samples UNION ALL SELECT MAX(ts) FROM engine_samples)`).Scan(&ts)
	if err != nil || !ts.Valid {
		return time.Time{}, false, err
	}
	return time.Unix(ts.Int64, 0), true, nil
}

const alertEventCols = `id, key, subject, severity, peak, text, started_at, cleared_at, ended`

func scanAlertEvents(rows *sql.Rows) ([]AlertEvent, error) {
	defer rows.Close()
	var out []AlertEvent
	for rows.Next() {
		var e AlertEvent
		var started int64
		var cleared sql.NullInt64
		if err := rows.Scan(&e.ID, &e.Key, &e.Subject, &e.Severity, &e.Peak, &e.Text, &started, &cleared, &e.Ended); err != nil {
			return nil, err
		}
		e.StartedAt = time.Unix(started, 0)
		if cleared.Valid {
			e.ClearedAt = time.Unix(cleared.Int64, 0)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// OpenAlertEvents is every event not yet ended, oldest first.
func (s *Store) OpenAlertEvents() ([]AlertEvent, error) {
	rows, err := s.r.Query(`SELECT ` + alertEventCols + ` FROM alert_events
		WHERE cleared_at IS NULL ORDER BY started_at, id`)
	if err != nil {
		return nil, err
	}
	return scanAlertEvents(rows)
}

// AlertEvents lists the events that started or ended at or after q.From (and
// started no later than q.To), newest first.
func (s *Store) AlertEvents(q AlertQuery) ([]AlertEvent, error) {
	var where []string
	args := []any{q.From.Unix(), q.From.Unix()}
	where = append(where, `(started_at >= ? OR cleared_at >= ?)`)
	if !q.To.IsZero() {
		where = append(where, `started_at <= ?`)
		args = append(args, q.To.Unix())
	}
	if q.Subject != "" {
		where = append(where, `subject = ?`)
		args = append(args, q.Subject)
	}
	if q.Severity != "" {
		where = append(where, `peak = ?`)
		args = append(args, q.Severity)
	}
	query := `SELECT ` + alertEventCols + ` FROM alert_events WHERE ` + strings.Join(where, " AND ") +
		` ORDER BY started_at DESC, id DESC`
	if q.Limit > 0 {
		query += ` LIMIT ?`
		args = append(args, q.Limit)
	}
	rows, err := s.r.Query(query, args...)
	if err != nil {
		return nil, err
	}
	return scanAlertEvents(rows)
}

func bucketSeconds(bucket time.Duration) int64 {
	if b := int64(bucket / time.Second); b > 0 {
		return b
	}
	return 1
}

func orUnknown(v sql.NullFloat64) float64 {
	if !v.Valid {
		return -1
	}
	return v.Float64
}

func orUnknownInt(v sql.NullFloat64) int64 {
	if !v.Valid {
		return -1
	}
	return int64(math.Round(v.Float64))
}

// HostSeries averages the host samples since a time into buckets. AVG skips
// NULL, so a bucket with no known value of a field reads back as -1.
func (s *Store) HostSeries(since time.Time, bucket time.Duration) ([]HostPoint, error) {
	rows, err := s.r.Query(`SELECT (ts / ?1) * ?1 AS b, AVG(cpu_pct), AVG(gpu_pct),
		AVG(CASE WHEN mem_total > 0 THEN mem_used * 100.0 / mem_total END),
		AVG(CASE WHEN disk_total > 0 THEN disk_used * 100.0 / disk_total END)
		FROM host_samples WHERE ts >= ?2 GROUP BY b ORDER BY b`, bucketSeconds(bucket), since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HostPoint
	for rows.Next() {
		var b int64
		var cpu, gpu, mem, disk sql.NullFloat64
		if err := rows.Scan(&b, &cpu, &gpu, &mem, &disk); err != nil {
			return nil, err
		}
		out = append(out, HostPoint{At: time.Unix(b, 0), CPUPct: orUnknown(cpu), GPUPct: orUnknown(gpu),
			MemPct: orUnknown(mem), DiskPct: orUnknown(disk)})
	}
	return out, rows.Err()
}

// EngineSeries averages one engine's samples since a time into buckets.
func (s *Store) EngineSeries(engineID int, since time.Time, bucket time.Duration) ([]EnginePoint, error) {
	rows, err := s.r.Query(`SELECT (ts / ?1) * ?1 AS b, AVG(active), AVG(mem_used), AVG(mem_ceiling),
		AVG(CASE WHEN state = 'running' THEN 1.0 WHEN state IS NOT NULL THEN 0.0 END)
		FROM engine_samples WHERE engine_id = ?2 AND ts >= ?3 GROUP BY b ORDER BY b`,
		bucketSeconds(bucket), engineID, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EnginePoint
	for rows.Next() {
		var b int64
		var active, used, ceiling, up sql.NullFloat64
		if err := rows.Scan(&b, &active, &used, &ceiling, &up); err != nil {
			return nil, err
		}
		out = append(out, EnginePoint{At: time.Unix(b, 0), Active: orUnknown(active),
			MemUsed: orUnknownInt(used), MemCeiling: orUnknownInt(ceiling), UpShare: orUnknown(up)})
	}
	return out, rows.Err()
}

// SpeedSeries is an engine's generation speed from the request log: per
// streamed request, output tokens over the time after the first token,
// averaged per bucket. oMLX's own figure is an average since it started, so
// it cannot show a change over a day.
func (s *Store) SpeedSeries(engineName string, since time.Time, bucket time.Duration) ([]SpeedPoint, error) {
	rows, err := s.r.Query(`SELECT (CAST(strftime('%s', ts) AS INTEGER) / ?1) * ?1 AS b,
		AVG(out_tokens * 1000.0 / (duration_ms - ttft_ms)), COUNT(*)
		FROM request_logs
		WHERE engine_name = ?2 AND ts >= ?3 AND streamed = 1 AND ttft_ms > 0
		  AND duration_ms > ttft_ms AND out_tokens > 0
		GROUP BY b ORDER BY b`,
		bucketSeconds(bucket), engineName, since.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SpeedPoint
	for rows.Next() {
		var p SpeedPoint
		var b int64
		if err := rows.Scan(&b, &p.OutTPS, &p.Requests); err != nil {
			return nil, err
		}
		p.At = time.Unix(b, 0)
		out = append(out, p)
	}
	return out, rows.Err()
}

// ModelSpeed is one model's output speed in tok/s: the average of the last
// hour, and that of its best hour in the 24 before it.
type ModelSpeed struct {
	Model     string
	Now, Best float64
}

// ModelSpeeds is each model's speed on an engine, measured as SpeedSeries
// does. An hour counts from three requests on; a model without a figure for
// both is left out, so what is compared is always one model with itself.
func (s *Store) ModelSpeeds(engineName string, now time.Time) ([]ModelSpeed, error) {
	rows, err := s.r.Query(`WITH hours AS (
			SELECT COALESCE(NULLIF(model_served,''), model_requested) AS model,
				(?1 - CAST(strftime('%s', ts) AS INTEGER)) / 3600 AS ago,
				AVG(out_tokens * 1000.0 / (duration_ms - ttft_ms)) AS tps
			FROM request_logs
			WHERE engine_name = ?2 AND ts > ?3 AND ts <= ?4 AND streamed = 1 AND ttft_ms > 0
			  AND duration_ms > ttft_ms AND out_tokens > 0
			GROUP BY model, ago HAVING COUNT(*) >= 3
		)
		SELECT model, MAX(CASE WHEN ago = 0 THEN tps END) AS now, MAX(CASE WHEN ago > 0 THEN tps END) AS best
		FROM hours WHERE model <> '' GROUP BY model
		HAVING now IS NOT NULL AND best IS NOT NULL ORDER BY model`,
		now.Unix(), engineName, now.Add(-25*time.Hour).UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ModelSpeed
	for rows.Next() {
		var m ModelSpeed
		if err := rows.Scan(&m.Model, &m.Now, &m.Best); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ModelsAnswered are the models an engine answered requests for from a time on,
// under the names they were asked for by and the names the engine gave.
func (s *Store) ModelsAnswered(engineName string, since time.Time) ([]string, error) {
	rows, err := s.r.Query(`SELECT model_requested FROM request_logs
			WHERE engine_name = ?1 AND ts >= ?2 AND status_code < 400 AND model_requested <> ''
		UNION SELECT model_served FROM request_logs
			WHERE engine_name = ?1 AND ts >= ?2 AND status_code < 400 AND model_served <> ''`,
		engineName, since.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// CountsSince counts requests, tokens and successful renders in the request
// log from a time on.
func (s *Store) CountsSince(since time.Time) (DayCounts, error) {
	var c DayCounts
	err := s.r.QueryRow(`SELECT COUNT(*), COALESCE(SUM(in_tokens + out_tokens), 0),
		COALESCE(SUM(CASE WHEN path = ?1 AND status_code < 400 THEN 1 ELSE 0 END), 0)
		FROM request_logs WHERE ts >= ?2`, imagesPath, since.UTC().Format(time.RFC3339)).
		Scan(&c.Requests, &c.Tokens, &c.Renders)
	if err != nil {
		return DayCounts{}, err
	}
	if err := s.r.QueryRow(`SELECT EXISTS(SELECT 1 FROM request_logs WHERE path = ?)`, imagesPath).
		Scan(&c.RendersEver); err != nil {
		return DayCounts{}, err
	}
	return c, nil
}

// PruneMonitor deletes samples older than sampleDays and events that ended
// more than eventDays ago; open events always stay. A value of 0 or less
// keeps that kind forever. Batched like PruneLogs, so the single writer is
// never held for long.
func (s *Store) PruneMonitor(now time.Time, sampleDays, eventDays int) (int64, error) {
	const batchSize = 500
	const maxBatches = 200
	type sweep struct {
		stmt   string
		cutoff int64
	}
	var sweeps []sweep
	if sampleDays > 0 {
		cut := now.AddDate(0, 0, -sampleDays).Unix()
		for _, t := range []string{"host_samples", "engine_samples"} {
			sweeps = append(sweeps, sweep{fmt.Sprintf(
				"DELETE FROM %s WHERE rowid IN (SELECT rowid FROM %s WHERE ts < ? LIMIT %d)", t, t, batchSize), cut})
		}
	}
	if eventDays > 0 {
		sweeps = append(sweeps, sweep{fmt.Sprintf(
			"DELETE FROM alert_events WHERE id IN (SELECT id FROM alert_events WHERE cleared_at IS NOT NULL AND cleared_at < ? LIMIT %d)",
			batchSize), now.AddDate(0, 0, -eventDays).Unix()})
	}
	var total int64
	for _, sw := range sweeps {
		for i := 0; i < maxBatches; i++ {
			res, err := s.w.Exec(sw.stmt, sw.cutoff)
			if err != nil {
				return total, fmt.Errorf("prune monitor: %w", err)
			}
			n, _ := res.RowsAffected()
			total += n
			if n < batchSize {
				break
			}
		}
	}
	return total, nil
}
