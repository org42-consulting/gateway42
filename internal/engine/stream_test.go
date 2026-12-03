package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

func TestStreamDeadlineIdleFiresOnSilence(t *testing.T) {
	withStreamBounds(t, 60*time.Millisecond, 0)
	d := NewStreamDeadline(context.Background(), StreamIdle, StreamMax)
	defer d.Stop()

	select {
	case <-d.Context().Done():
	case <-time.After(2 * time.Second):
		t.Fatal("idle deadline never fired")
	}
	if got := d.Cause(); !errors.Is(got, ErrStreamIdle) {
		t.Errorf("cause = %v, want %v", got, ErrStreamIdle)
	}
}

// TestStreamDeadlineTouchesHoldItOpen is the regression that matters: steady
// progress past the idle bound must not end the stream. The loop runs 1.5x the
// idle gap, so a whole-duration cap of that length would have cut it.
func TestStreamDeadlineTouchesHoldItOpen(t *testing.T) {
	idle := 60 * time.Millisecond
	withStreamBounds(t, idle, 0)
	d := NewStreamDeadline(context.Background(), StreamIdle, StreamMax)
	defer d.Stop()

	started := time.Now()
	watch := started.Add(idle + idle/2)
	for time.Now().Before(watch) {
		select {
		case <-d.Context().Done():
			t.Fatalf("capped after %v of steady progress, inside a %v idle gap",
				time.Since(started), idle)
		default:
		}
		time.Sleep(idle / 6)
		d.Touch()
	}
	if cause := d.Cause(); cause != nil {
		t.Errorf("cause = %v, want none while the stream keeps producing", cause)
	}
}

// TestStreamDeadlineOverallCeilingFiresDespiteProgress covers the backstop: an
// engine that dribbles bytes forever still gives up its concurrency slot.
func TestStreamDeadlineOverallCeilingFiresDespiteProgress(t *testing.T) {
	withStreamBounds(t, 10*time.Second, 80*time.Millisecond)
	d := NewStreamDeadline(context.Background(), StreamIdle, StreamMax)
	defer d.Stop()

	for {
		select {
		case <-d.Context().Done():
			if got := d.Cause(); !errors.Is(got, ErrStreamDeadline) {
				t.Errorf("cause = %v, want %v", got, ErrStreamDeadline)
			}
			return
		default:
		}
		time.Sleep(5 * time.Millisecond)
		d.Touch()
	}
}

// A client hanging up is not a timeout. Mislabelling it as one would bury real
// disconnects under the timeout counter.
func TestStreamDeadlineClientDisconnectIsNotATimeout(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	d := NewStreamDeadline(parent, time.Hour, time.Hour)
	defer d.Stop()

	cancel()
	<-d.Context().Done()
	if cause := d.Cause(); cause != nil {
		t.Errorf("cause = %v, want none — a disconnect is not a timeout", cause)
	}
	if !errors.Is(d.Context().Err(), context.Canceled) {
		t.Errorf("ctx.Err() = %v, want context.Canceled", d.Context().Err())
	}
}

func TestStreamDeadlineStopDisarmsTheTimer(t *testing.T) {
	withStreamBounds(t, 40*time.Millisecond, 0)
	d := NewStreamDeadline(context.Background(), StreamIdle, StreamMax)
	d.Stop()

	// The cause alone cannot show a leaked timer — stop() already cancelled, so
	// a later fire is a no-op. Ask the timer itself whether it is still armed:
	// a leaked one keeps the deadline (and its response body) reachable for the
	// whole idle window after the request is over.
	if d.timer.Stop() {
		t.Error("timer still armed after stop()")
	}
	time.Sleep(100 * time.Millisecond)
	if cause := d.Cause(); cause != nil {
		t.Errorf("cause = %v after stop, want none — a finished request must not read as a timeout", cause)
	}
}

// TestStreamDeadlineCeilingPrecedesIdle checks the timer is armed for the sooner
// of the two bounds, so a ceiling shorter than the idle gap still fires.
func TestStreamDeadlineCeilingPrecedesIdle(t *testing.T) {
	withStreamBounds(t, time.Hour, 50*time.Millisecond)
	d := NewStreamDeadline(context.Background(), StreamIdle, StreamMax)
	defer d.Stop()

	if got := d.until(); got > 100*time.Millisecond {
		t.Errorf("armed for %v, want the 50ms ceiling rather than the 1h idle gap", got)
	}
	select {
	case <-d.Context().Done():
	case <-time.After(2 * time.Second):
		t.Fatal("ceiling never fired")
	}
	if cause := d.Cause(); !errors.Is(cause, ErrStreamDeadline) {
		t.Errorf("cause = %v, want %v", cause, ErrStreamDeadline)
	}
}

// TestDeadlineCauseSurvivesStop protects the ordering the audit depends on: the
// handler defers stop(), so reading the cause after the loop must still see the
// timeout that fired rather than the cancellation stop() records.
func TestDeadlineCauseSurvivesStop(t *testing.T) {
	withStreamBounds(t, 30*time.Millisecond, 0)
	d := NewStreamDeadline(context.Background(), StreamIdle, StreamMax)
	<-d.Context().Done()
	d.Stop()

	if cause := d.Cause(); !errors.Is(cause, ErrStreamIdle) {
		t.Errorf("cause = %v after stop, want the original %v", cause, ErrStreamIdle)
	}
}

// withStreamBounds points the two stream bounds at test lengths and restores
// them afterwards. Not parallel-safe — they are process-wide.
func withStreamBounds(t *testing.T, idle, overall time.Duration) {
	t.Helper()
	prevIdle, prevMax := StreamIdle, StreamMax
	StreamIdle, StreamMax = idle, overall
	t.Cleanup(func() { StreamIdle, StreamMax = prevIdle, prevMax })
}

// oMLX keeps a stream alive during a long prefill with SSE comments, which
// the frame parser skips. Those bytes must still count as engine activity, or
// a prompt that takes longer than streamIdle to prefill is cut off.
func TestKeepAliveCommentsHoldTheIdleDeadline(t *testing.T) {
	d := NewStreamDeadline(t.Context(), 80*time.Millisecond, time.Minute)
	defer d.Stop()

	pr, pw := io.Pipe()
	go func() {
		for i := 0; i < 8; i++ { // 8 × 30ms = 240ms of "prefill", 3× the idle gap
			time.Sleep(30 * time.Millisecond)
			pw.Write([]byte(": keep-alive\n\n"))
		}
		pw.Write([]byte(`data: {"choices":[{"delta":{"content":"hi"}}]}` + "\n\n"))
		pw.Close()
	}()

	body := TouchOnRead(d.Context(), pr)
	s := &passthroughStream{body: io.NopCloser(body), scanner: NewStreamScanner(body)}
	payload, _, err := s.Recv()
	if err != nil || !bytes.Contains(payload, []byte(`"hi"`)) {
		t.Fatalf("Recv = %q, %v", payload, err)
	}
	if cause := d.Cause(); cause != nil {
		t.Fatalf("deadline fired during keep-alives: %v", cause)
	}
}

// Silence still ends a stream: the wrapper counts bytes, not time.
func TestSilentEngineStillHitsIdleDeadline(t *testing.T) {
	d := NewStreamDeadline(t.Context(), 40*time.Millisecond, time.Minute)
	defer d.Stop()
	pr, pw := io.Pipe()
	defer pw.Close()
	_ = TouchOnRead(d.Context(), pr)
	select {
	case <-d.Context().Done():
	case <-time.After(time.Second):
		t.Fatal("idle deadline never fired")
	}
	if d.Cause() != ErrStreamIdle {
		t.Fatalf("cause = %v, want ErrStreamIdle", d.Cause())
	}
}
