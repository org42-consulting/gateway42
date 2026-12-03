package httpx

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPanicStatusReflectsCommitment(t *testing.T) {
	fresh := NewRecorder(httptest.NewRecorder())
	if got := PanicStatus(fresh); got != http.StatusInternalServerError {
		t.Errorf("uncommitted: panicStatus = %d, want 500", got)
	}

	committed := NewRecorder(httptest.NewRecorder())
	committed.WriteHeader(http.StatusOK)
	if got := PanicStatus(committed); got != http.StatusOK {
		t.Errorf("committed: panicStatus = %d, want 200", got)
	}

	// An implicit 200 from a bare Write counts as committed too, which is the
	// case a rendered template hits.
	implicit := NewRecorder(httptest.NewRecorder())
	implicit.Write([]byte("half a page"))
	if got := PanicStatus(implicit); got != http.StatusOK {
		t.Errorf("implicit commit: panicStatus = %d, want 200", got)
	}
}

