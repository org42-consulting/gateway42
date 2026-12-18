package store

import (
	"sync"
	"testing"
	"time"
)

func refusals(t *testing.T, from, to time.Time) map[string]int {
	t.Helper()
	rows, err := st.RateLimitedHours(from, to)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, r := range rows {
		out[r.Client+"@"+r.Hour.Format("15:04Z")] = r.N
	}
	return out
}

func TestRateLimitedCountsPerClientPerHour(t *testing.T) {
	withTestDB(t)
	st.CountRateLimited("a", hour9.Add(10*time.Minute))
	st.CountRateLimited("a", hour9.Add(50*time.Minute))
	st.CountRateLimited("a", hour9.Add(61*time.Minute))
	st.CountRateLimited("b", hour9.Add(30*time.Minute))
	if err := st.FlushRateLimited(); err != nil {
		t.Fatal(err)
	}
	got := refusals(t, hour9.Add(-time.Hour), hour9.Add(2*time.Hour))
	want := map[string]int{"a@09:00Z": 2, "a@10:00Z": 1, "b@09:00Z": 1}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %d, want %d (all: %v)", k, got[k], v, got)
		}
	}
	if late := refusals(t, hour9.Add(time.Hour), hour9.Add(2*time.Hour)); len(late) != 1 || late["a@10:00Z"] != 1 {
		t.Errorf("10:00–11:00 = %v, want only a@10:00Z = 1", late)
	}
}

func TestRateLimitFloodWritesOneRowPerHour(t *testing.T) {
	withTestDB(t)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 6250; i++ {
				st.CountRateLimited("runaway", hour9.Add(time.Duration(i%3600)*time.Second))
			}
		}()
	}
	wg.Wait()
	if err := st.FlushRateLimited(); err != nil {
		t.Fatal(err)
	}
	var rows, n int
	if err := dbRead.QueryRow(`SELECT COUNT(*), SUM(n) FROM rate_limited`).Scan(&rows, &n); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || n != 50_000 {
		t.Fatalf("rows=%d n=%d, want one row of 50000", rows, n)
	}
	st.CountRateLimited("runaway", hour9)
	if err := st.FlushRateLimited(); err != nil {
		t.Fatal(err)
	}
	if err := dbRead.QueryRow(`SELECT COUNT(*), SUM(n) FROM rate_limited`).Scan(&rows, &n); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || n != 50_001 {
		t.Fatalf("after one more: rows=%d n=%d, want one row of 50001", rows, n)
	}
}

func TestRateLimitedPrunedAndReset(t *testing.T) {
	withTestDB(t)
	st.opts.LogRetentionDays = 30
	old := time.Now().UTC().AddDate(0, 0, -40).Truncate(time.Hour)
	recent := time.Now().UTC().Add(-time.Hour).Truncate(time.Hour)
	st.CountRateLimited("a", old)
	st.CountRateLimited("a", recent)
	if err := st.FlushRateLimited(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.PruneLogs(); err != nil {
		t.Fatal(err)
	}
	got := refusals(t, old.Add(-time.Hour), time.Now().Add(time.Hour))
	if len(got) != 1 || got["a@"+recent.Format("15:04Z")] != 1 {
		t.Fatalf("after prune: %v, want only the recent hour", got)
	}

	st.CountRateLimited("a", recent) // held in memory, not yet written
	if err := st.ResetSystem(); err != nil {
		t.Fatal(err)
	}
	if err := st.FlushRateLimited(); err != nil {
		t.Fatal(err)
	}
	if got := refusals(t, old, time.Now().Add(time.Hour)); len(got) != 0 {
		t.Fatalf("after reset: %v, want nothing", got)
	}
}
