package store

// Requests the rate limit turns away. The limiter answers before the request
// log runs, so a refused request has no request_logs row. Logging each one
// would let a client looping against its limit add a row per refusal; instead
// they are counted per client per UTC hour, in memory, and written every few
// seconds: a flood costs one map increment per request and one row per client
// per hour.

import (
	"context"
	"log/slog"
	"time"
)

type hourClient struct {
	hour   string // UTC hour, RFC 3339
	client string
}

// RefusalHour is one client's refusals by the rate limit in one UTC hour.
type RefusalHour struct {
	Hour   time.Time // UTC, start of the hour
	Client string
	N      int
}

// CountRateLimited records one refused request. It only touches memory, so it
// never waits on the database, whatever the rate.
func (s *Store) CountRateLimited(client string, at time.Time) {
	k := hourClient{at.UTC().Truncate(time.Hour).Format(time.RFC3339), client}
	s.refusedMu.Lock()
	if s.refused == nil {
		s.refused = map[hourClient]int{}
	}
	s.refused[k]++
	s.refusedMu.Unlock()
}

// FlushRateLimited writes the counts held in memory in one transaction, adding
// to what an hour already has. On failure the counts are kept for the next
// flush.
func (s *Store) FlushRateLimited() error {
	s.refusedMu.Lock()
	pending := s.refused
	s.refused = nil
	s.refusedMu.Unlock()
	if len(pending) == 0 {
		return nil
	}
	err := s.writeRefusals(pending)
	if err != nil {
		s.refusedMu.Lock()
		if s.refused == nil {
			s.refused = map[hourClient]int{}
		}
		for k, n := range pending {
			s.refused[k] += n
		}
		s.refusedMu.Unlock()
	}
	return err
}

func (s *Store) writeRefusals(pending map[hourClient]int) error {
	tx, err := s.w.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`INSERT INTO rate_limited(hour, user_name, n) VALUES(?,?,?)
		ON CONFLICT(hour, user_name) DO UPDATE SET n = n + excluded.n`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for k, n := range pending {
		if _, err := stmt.Exec(k.hour, k.client, n); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RateLimitedHours returns the written refusals for hours in [from, to).
func (s *Store) RateLimitedHours(from, to time.Time) ([]RefusalHour, error) {
	rows, err := s.r.Query(`SELECT hour, user_name, n FROM rate_limited
		WHERE hour >= ? AND hour < ? ORDER BY hour, user_name`,
		from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RefusalHour
	for rows.Next() {
		var r RefusalHour
		var h string
		if err := rows.Scan(&h, &r.Client, &r.N); err != nil {
			return nil, err
		}
		if r.Hour, err = time.Parse(time.RFC3339, h); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// clearRefusals forgets the counts held in memory (ResetSystem).
func (s *Store) clearRefusals() {
	s.refusedMu.Lock()
	s.refused = nil
	s.refusedMu.Unlock()
}

// runRefusalFlusher writes the counts every interval, and once more when ctx
// ends.
func (s *Store) runRefusalFlusher(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	warned := false
	flush := func() {
		if err := s.FlushRateLimited(); err != nil {
			if !warned {
				slog.Warn("writing rate-limit refusal counts failed; keeping them for the next try", "err", err)
				warned = true
			}
			return
		}
		warned = false
	}
	for {
		select {
		case <-ctx.Done():
			flush()
			return
		case <-t.C:
			flush()
		}
	}
}
