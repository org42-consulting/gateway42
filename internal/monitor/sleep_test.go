package monitor

import (
	"context"
	"testing"
	"time"
	"unsafe"

	"gateway42/internal/alert"
	"gateway42/internal/store"
)

// wallOnly moves a time's wall clock by d and leaves its monotonic reading
// alone: what time.Now returns after macOS slept for d, because the monotonic
// clock stands still while the Mac sleeps.
func wallOnly(t *testing.T, at time.Time, d time.Duration) time.Time {
	t.Helper()
	moved := at
	// The wall seconds sit above 30 bits of nanoseconds (package time, Time.wall).
	*(*uint64)(unsafe.Pointer(&moved)) += uint64(d/time.Second) << 30
	if moved.Sub(at) != 0 || moved.Round(0).Sub(at.Round(0)) != d {
		t.Fatalf("time.Time is laid out differently in this Go version: monotonic moved %v, wall %v",
			moved.Sub(at), moved.Round(0).Sub(at.Round(0)))
	}
	return moved
}

func TestTickAfterMacSleepRecordsGap(t *testing.T) {
	fs, b, clk := newFakeStore(), newBox(), &clock{t: time.Now()}
	b.set(1, down())
	m := newMon(fs, b, clk)
	tickEvery(m, clk, 2) // engine-down opens at the second tick
	last := clk.now().Round(0)

	clk.mu.Lock()
	clk.t = wallOnly(t, clk.t.Add(15*time.Second), 8*time.Hour)
	clk.mu.Unlock()
	m.Tick(context.Background())

	gaps := fs.find(alert.KeyGap, alert.SubjectGateway)
	if len(gaps) != 1 || !gaps[0].StartedAt.Equal(last) || gaps[0].ClearedAt.Sub(last) != 8*time.Hour+15*time.Second {
		t.Fatalf("gap events after eight hours asleep = %+v, want one from %v", gaps, last)
	}
	if downs := fs.find(alert.KeyEngineDown, "engine:1"); downs[0].Ended != store.EndedGatewayStopped {
		t.Errorf("the alert open before the sleep = %+v, want it ended at the last check", downs[0])
	}
	// What pages compare with their own clock must not carry the reading either.
	if at := m.Latest().At; at != at.Round(0) {
		t.Errorf("Latest().At = %v still has a monotonic reading", at)
	}
}
