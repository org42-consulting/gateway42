package store

import (
	"database/sql"
	"math"
	"sort"
	"time"
)

// RenderStats is what the request log says about one engine's renders since a time.
type RenderStats struct {
	Renders, Failed int64 // Renders counts every image request, the failed ones too
	AvgMS           int64 // over renders that succeeded; -1 when none did
}

// RenderStats counts engineName's image requests in the request log from
// since on. A render failed when gateway42 answered it with 400 or above.
func (s *Store) RenderStats(engineName string, since time.Time) (RenderStats, error) {
	var r RenderStats
	var avg sql.NullFloat64
	err := s.r.QueryRow(`SELECT COUNT(*),
		COALESCE(SUM(CASE WHEN status_code >= 400 THEN 1 ELSE 0 END), 0),
		AVG(CASE WHEN status_code < 400 THEN duration_ms END)
		FROM request_logs WHERE path = ?1 AND engine_name = ?2 AND ts >= ?3`,
		imagesPath, engineName, since.UTC().Format(time.RFC3339)).Scan(&r.Renders, &r.Failed, &avg)
	if err != nil {
		return RenderStats{}, err
	}
	r.AvgMS = -1
	if avg.Valid {
		r.AvgMS = int64(math.Round(avg.Float64))
	}
	return r, nil
}

// RenderDay is one local day of an engine's renders.
type RenderDay struct {
	Day             time.Time // local midnight
	Renders, Failed int64
	AvgMS           int64 // -1 when none succeeded
}

// RenderClient is one client's renders on an engine.
type RenderClient struct {
	Client          string // user_name; "" when the request carried none
	Renders, Failed int64
	AvgMS           int64 // -1 when none succeeded
}

// RenderDays is engineName's renders from since on, by day in loc, newest
// first; only days with renders. The days are counted here, not in SQL: ts
// is UTC and a day in loc need not be 24 hours.
func (s *Store) RenderDays(engineName string, since time.Time, loc *time.Location) ([]RenderDay, error) {
	rows, err := s.r.Query(`SELECT ts, status_code, duration_ms FROM request_logs
		WHERE path = ?1 AND engine_name = ?2 AND ts >= ?3`, imagesPath, engineName, since.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type acc struct {
		RenderDay
		okMS, ok int64
	}
	days := map[time.Time]*acc{}
	for rows.Next() {
		var ts string
		var status int
		var ms int64
		if err := rows.Scan(&ts, &status, &ms); err != nil {
			return nil, err
		}
		t, err := time.Parse(time.RFC3339, ts)
		if err != nil {
			continue
		}
		y, m, d := t.In(loc).Date()
		day := time.Date(y, m, d, 0, 0, 0, 0, loc)
		a := days[day]
		if a == nil {
			a = &acc{RenderDay: RenderDay{Day: day}}
			days[day] = a
		}
		a.Renders++
		if status >= 400 {
			a.Failed++
		} else {
			a.ok++
			a.okMS += ms
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]RenderDay, 0, len(days))
	for _, a := range days {
		a.AvgMS = -1
		if a.ok > 0 {
			a.AvgMS = int64(math.Round(float64(a.okMS) / float64(a.ok)))
		}
		out = append(out, a.RenderDay)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Day.After(out[j].Day) })
	return out, nil
}

// RenderClients is engineName's renders from since on, by client, most
// renders first (then by name).
func (s *Store) RenderClients(engineName string, since time.Time) ([]RenderClient, error) {
	rows, err := s.r.Query(`SELECT user_name, COUNT(*),
		COALESCE(SUM(CASE WHEN status_code >= 400 THEN 1 ELSE 0 END), 0),
		AVG(CASE WHEN status_code < 400 THEN duration_ms END)
		FROM request_logs WHERE path = ?1 AND engine_name = ?2 AND ts >= ?3
		GROUP BY user_name ORDER BY COUNT(*) DESC, user_name`, imagesPath, engineName, since.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RenderClient{}
	for rows.Next() {
		var c RenderClient
		var avg sql.NullFloat64
		if err := rows.Scan(&c.Client, &c.Renders, &c.Failed, &avg); err != nil {
			return nil, err
		}
		c.AvgMS = -1
		if avg.Valid {
			c.AvgMS = int64(math.Round(avg.Float64))
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
