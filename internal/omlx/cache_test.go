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
