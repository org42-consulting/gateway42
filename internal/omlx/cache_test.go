package omlx

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"
)

func TestCacheReusesWithinTTL(t *testing.T) {
	f := newFake(t)
	c := NewCache(time.Minute)
	a := adapter(f, testKey)
	c.Get(t.Context(), 1, "studio", a)
	o := c.Get(t.Context(), 1, "studio", a)
	if n := f.hit("/api/status"); n != 1 {
		t.Errorf("/api/status fetched %d times, want 1", n)
	}
	if o.Version != "0.7.3" {
		t.Errorf("cached overview = %+v", o)
	}
}

func TestCacheRefetchesAfterTTL(t *testing.T) {
	f := newFake(t)
	c := NewCache(10 * time.Millisecond)
	a := adapter(f, testKey)
	c.Get(t.Context(), 1, "studio", a)
	time.Sleep(20 * time.Millisecond)
	c.Get(t.Context(), 1, "studio", a)
	// The refresh may finish just after Get returns the previous overview.
	for i := 0; i < 50 && f.hit("/api/status") < 2; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if n := f.hit("/api/status"); n != 2 {
		t.Errorf("/api/status fetched %d times, want 2", n)
	}
}

func TestCacheCoalescesConcurrent(t *testing.T) {
	f := newFake(t)
	c := NewCache(time.Minute)
	a := adapter(f, testKey)
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() { c.Get(t.Context(), 1, "studio", a) })
	}
	wg.Wait()
	if n := f.hit("/api/status"); n != 1 {
		t.Errorf("/api/status fetched %d times by 10 concurrent callers, want 1", n)
	}
}

func TestCacheCallerDeadlineReturnsEarly(t *testing.T) {
	f := newFake(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	f.override["/health"] = func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
	}
	c := NewCache(time.Minute)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	o := c.Get(ctx, 1, "studio", adapter(f, testKey))
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Get ignored the caller's deadline: %v", d)
	}
	if o.State != StateDown || o.Errors["status"] != "timed out" {
		t.Errorf("overview on caller timeout = %q %v", o.State, o.Errors)
	}
}

func TestCacheServesStaleWhenRefreshHangs(t *testing.T) {
	f := newFake(t)
	c := NewCache(10 * time.Millisecond)
	a := adapter(f, testKey)
	c.Get(t.Context(), 1, "studio", a)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	f.mu.Lock()
	f.override["/api/status"] = func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
	}
	f.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	start := time.Now()
	o := c.Get(t.Context(), 1, "studio", a) // caller would wait up to 10s
	if d := time.Since(start); d > staleGrace+300*time.Millisecond {
		t.Fatalf("expired entry with a hung refresh took %v; want about staleGrace", d)
	}
	if o.Version != "0.7.3" {
		t.Errorf("want the previous overview, got %+v", o)
	}
}

func TestCacheKeepsLastValuesWhenDown(t *testing.T) {
	f := newFake(t)
	c := NewCache(10 * time.Millisecond)
	a := adapter(f, testKey)
	c.Get(t.Context(), 1, "studio", a)
	f.srv.Close()
	time.Sleep(20 * time.Millisecond)
	// The first Get after the outage may still return the cached overview
	// while the refresh runs; wait for the refresh to land.
	var o Overview
	for range 50 {
		o = c.Get(t.Context(), 1, "studio", a)
		if o.State == StateDown {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if o.State != StateDown || !o.Stale || o.LastOKAt.IsZero() {
		t.Fatalf("down overview = state %q stale %v lastOK %v", o.State, o.Stale, o.LastOKAt)
	}
	if o.Version != "0.7.3" || len(o.Models) != 2 || o.MemCeiling != 54000000000 {
		t.Errorf("last values not kept: %+v", o)
	}
}

// A fetch that was already running when Invalidate came in may answer from
// before the action; it serves the callers waiting on it but is not trusted
// as fresh, so the next Get reads oMLX again.
func TestCacheInvalidateDuringFetch(t *testing.T) {
	f := newFake(t)
	release := make(chan struct{})
	f.override["/health"] = func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.Write([]byte(`{"status":"healthy"}`))
	}
	c := NewCache(time.Minute)
	a := adapter(f, testKey)
	done := make(chan struct{})
	go func() { c.Get(context.Background(), 1, "studio", a); close(done) }()
	for i := 0; i < 200 && f.hit("/health") == 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	c.Invalidate(1)
	close(release)
	<-done
	c.Get(t.Context(), 1, "studio", a)
	for i := 0; i < 100 && f.hit("/api/status") < 2; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if n := f.hit("/api/status"); n != 2 {
		t.Errorf("/api/status fetched %d times, want 2 (the invalidated fetch and a new one)", n)
	}
}

func TestSnapshotReportsTotalRequests(t *testing.T) {
	f := newFake(t)
	if o := Snapshot(t.Context(), 1, "studio", adapter(f, testKey)); o.TotalRequests != 1234 {
		t.Errorf("TotalRequests = %d, want 1234 from /api/status", o.TotalRequests)
	}
}

// Read is the monitor's way in: it never settles for the previous overview
// after staleGrace, so a slow oMLX does not make every reading a tick late.
func TestCacheReadWaitsPastStaleGrace(t *testing.T) {
	f := newFake(t)
	c := NewCache(10 * time.Millisecond)
	a := adapter(f, testKey)
	c.Read(t.Context(), 1, "studio", a)
	f.mu.Lock()
	f.override["/api/status"] = func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(staleGrace + 300*time.Millisecond)
		w.Write([]byte(`{"version":"0.7.4","total_requests":99}`))
	}
	f.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	o := c.Read(t.Context(), 1, "studio", a)
	if o.Version != "0.7.4" || o.TotalRequests != 99 {
		t.Errorf("Read returned version %q total %d; want the fresh 0.7.4 / 99", o.Version, o.TotalRequests)
	}
	// It still honours the caller's deadline.
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	time.Sleep(20 * time.Millisecond)
	start := time.Now()
	c.Read(ctx, 1, "studio", a)
	if d := time.Since(start); d > staleGrace {
		t.Errorf("Read ignored the caller's deadline: %v", d)
	}
}
