package store

import (
	"fmt"
	"math/rand"
	"path/filepath"
	"testing"
	"time"
)

// BenchmarkUsageQueries30Days is the Usage page's reads for 30 days on a full
// request log: 300,000 rows, 10 clients, 8 models, 2 engines. The spec's
// fallback for a slow page is an hourly roll-up the monitor keeps; this says
// whether it is needed. Run:
//
//	go test ./internal/store -run '^$' -bench UsageQueries30Days -benchtime 3x
func BenchmarkUsageQueries30Days(b *testing.B) {
	s, err := Open(Options{DBPath: filepath.Join(b.TempDir(), "gateway.db"), MaxMsgLen: 1024})
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	now := time.Now().UTC()
	rng := rand.New(rand.NewSource(1))
	tx, err := s.w.Begin()
	if err != nil {
		b.Fatal(err)
	}
	stmt, err := tx.Prepare(`INSERT INTO request_logs(ts, method, path, client_ip, user_name, status_code,
		model_served, engine_name, streamed, ttft_ms, duration_ms, in_tokens, out_tokens, upstream_error)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		b.Fatal(err)
	}
	for i := 0; i < 300_000; i++ {
		ts := now.Add(-time.Duration(rng.Int63n(int64(30 * 24 * time.Hour)))).Format(time.RFC3339)
		path, engine, model := "/v1/chat/completions", "omlx", fmt.Sprintf("model-%d", rng.Intn(7))
		status, upstream := 200, ""
		if rng.Intn(20) == 0 {
			path, engine, model = RenderPath, "mfluxible", "flux2-klein-4b"
		}
		if rng.Intn(50) == 0 {
			status, upstream = 502, "engine down"
		}
		ttft := 100 + rng.Intn(2000)
		if _, err := stmt.Exec(ts, "POST", path, "10.0.0.1", fmt.Sprintf("client-%d", rng.Intn(10)), status,
			model, engine, 1, ttft, ttft+rng.Intn(20000), rng.Intn(4000), rng.Intn(1000), upstream); err != nil {
			b.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	from := now.AddDate(0, 0, -30)
	b.Run("page", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := s.UsageHours(from, now); err != nil {
				b.Fatal(err)
			}
			if _, err := s.UsageHours(from.AddDate(0, 0, -30), from); err != nil {
				b.Fatal(err)
			}
			if _, err := s.RateLimitedHours(from, now); err != nil {
				b.Fatal(err)
			}
			if _, err := s.SpeedSamples(from, now, UsageScope{}); err != nil {
				b.Fatal(err)
			}
			if _, _, err := s.OldestRequestLog(); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("hours", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := s.UsageHours(from, now); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("speed", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := s.SpeedSamples(from, now, UsageScope{}); err != nil {
				b.Fatal(err)
			}
		}
	})
}
