package task

import (
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// A panicking Execute must not kill the task goroutine (in
// production that would crash the whole process and every node);
// the task recovers and runs again next cycle.
func TestTaskPanicRecovery(t *testing.T) {
	var calls atomic.Int32
	ts := &Task{
		Interval: time.Second, // effectiveInterval floor
		Execute: func() error {
			calls.Add(1)
			panic("boom from malformed panel data")
		},
	}
	// Direct execute: panic is recovered, reported as nil error.
	if err := ts.execute(); err != nil {
		t.Fatalf("execute err=%v, want nil after recovery", err)
	}
	if err := ts.Start(true); err != nil {
		t.Fatal(err)
	}
	defer ts.Close()
	// First (immediate) run panics; the goroutine must survive to
	// run again after the interval.
	deadline := time.Now().Add(4 * time.Second)
	for calls.Load() < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("calls=%d, task did not continue after panic", calls.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Restarting a task (interval-change path: Close+Start, including
// from inside Execute itself) must not duplicate the goroutine or
// leak goroutines across many cycles.
func TestTaskRestartChurnNoDuplicate(t *testing.T) {
	var running atomic.Int32
	var maxRunning atomic.Int32
	var calls atomic.Int32
	var ts *Task
	ts = &Task{
		Interval: time.Second,
		Execute: func() error {
			cur := running.Add(1)
			for {
				old := maxRunning.Load()
				if cur <= old || maxRunning.CompareAndSwap(old, cur) {
					break
				}
			}
			time.Sleep(time.Millisecond)
			running.Add(-1)
			calls.Add(1)
			// Simulate the interval-change restart from within
			// Execute, as nodeInfoMonitor does.
			ts.Close()
			_ = ts.Start(false)
			return nil
		},
	}
	before := runtime.NumGoroutine()
	for i := 0; i < 100; i++ {
		ts.Close()
		if err := ts.Start(true); err != nil {
			t.Fatal(err)
		}
		// Wait for this execution to finish before the next
		// restart, as in production where the restart happens
		// inside Execute and the new run waits a full interval.
		// (Close does not wait for a running Execute; callers
		// that need single-flight hold their own lock, as the
		// controller tasks do.)
		deadline := time.Now().Add(3 * time.Second)
		for calls.Load() < int32(i+1) || running.Load() != 0 {
			if time.Now().After(deadline) {
				t.Fatal("execution stuck")
			}
			time.Sleep(time.Millisecond)
		}
	}
	// Let the last immediate execution finish.
	deadline := time.Now().Add(3 * time.Second)
	for running.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("execution stuck")
		}
		time.Sleep(10 * time.Millisecond)
	}
	ts.Close()
	time.Sleep(100 * time.Millisecond)
	if maxRunning.Load() > 1 {
		t.Fatalf("max concurrent executions=%d, task duplicated on restart", maxRunning.Load())
	}
	if calls.Load() == 0 {
		t.Fatal("Execute never ran")
	}
	if after := runtime.NumGoroutine(); after > before+2 {
		t.Fatalf("goroutines %d -> %d after churn", before, after)
	}
}

// Close is idempotent and Start on a running task is a no-op.
func TestTaskCloseIdempotent(t *testing.T) {
	ts := &Task{Interval: time.Hour, Execute: func() error { return nil }}
	if err := ts.Start(false); err != nil {
		t.Fatal(err)
	}
	if err := ts.Start(false); err != nil {
		t.Fatal(err)
	}
	ts.Close()
	ts.Close()
	// Restart after close works.
	if err := ts.Start(false); err != nil {
		t.Fatal(err)
	}
	ts.Close()
}
