package host

import (
	"context"
	"testing"
	"time"
)

// A tool that is killed can leave a child holding its output open; waiting for
// that child would hold up every later check.
func TestRunnerReturnsWhenAChildKeepsTheOutputOpen(t *testing.T) {
	for name, call := range map[string]func(ctx context.Context) ([]byte, error){
		"Output": func(ctx context.Context) ([]byte, error) { return Exec.Output(ctx, "sh", "-c", "sleep 20 & sleep 20") },
		"Run":    func(ctx context.Context) ([]byte, error) { return Exec.Run(ctx, "sh", "-c", "sleep 20 & sleep 20") },
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		start := time.Now()
		_, err := call(ctx)
		cancel()
		if err == nil {
			t.Errorf("%s: no error from a tool that was cut off", name)
		}
		if took := time.Since(start); took > 8*time.Second {
			t.Errorf("%s returned after %v, want about two seconds after the timeout", name, took.Round(time.Second))
		}
	}
}

// A tool that finished well is a success, whatever it left running.
func TestRunnerKeepsTheAnswerOfAFinishedTool(t *testing.T) {
	start := time.Now()
	out, err := Exec.Output(context.Background(), "sh", "-c", "sleep 20 & echo hi")
	if err != nil || string(out) != "hi\n" {
		t.Errorf("Output = %q, %v; want hi", out, err)
	}
	out, err = Exec.Run(context.Background(), "sh", "-c", "sleep 20 & echo hi")
	if err != nil || string(out) != "hi\n" {
		t.Errorf("Run = %q, %v; want hi", out, err)
	}
	if took := time.Since(start); took > 12*time.Second {
		t.Errorf("both took %v, want about two seconds each", took.Round(time.Second))
	}
}
