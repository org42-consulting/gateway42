package main

import (
	"testing"
	"time"
)

func TestWaitAtMost(t *testing.T) {
	done := make(chan struct{})
	if waitAtMost(done, 10*time.Millisecond) {
		t.Error("a wait that ran out reported the work as done")
	}
	close(done)
	if !waitAtMost(done, time.Minute) {
		t.Error("finished work was not seen")
	}
}
