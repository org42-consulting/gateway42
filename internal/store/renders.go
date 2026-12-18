package store

import (
	"database/sql"
	"math"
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
