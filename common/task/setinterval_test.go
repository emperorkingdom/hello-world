package task

import (
	"sync/atomic"
	"testing"
	"time"
)

// SetInterval must take effect promptly instead of after the old
// (possibly 24h) interval elapses.
func TestSetIntervalWakesLoop(t *testing.T) {
	var runs atomic.Int32
	task := &Task{
		Interval: time.Hour,
		Execute: func() error {
			runs.Add(1)
			return nil
		},
	}
	if err := task.Start(false); err != nil {
		t.Fatal(err)
	}
	defer task.Close()
	// Effective interval floors at 1s; with the old loop the first
	// run would be an hour away.
	task.SetInterval(time.Second)
	deadline := time.Now().Add(3 * time.Second)
	for runs.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if runs.Load() == 0 {
		t.Fatal("task did not run after SetInterval shrink")
	}
}

func TestEffectiveIntervalCap(t *testing.T) {
	if got := effectiveInterval(365 * 24 * time.Hour); got != 7*24*time.Hour {
		t.Fatalf("effectiveInterval(1y)=%v, want 7d cap", got)
	}
	if got := effectiveInterval(24 * time.Hour); got != 24*time.Hour {
		t.Fatalf("effectiveInterval(24h)=%v, want 24h", got)
	}
}
