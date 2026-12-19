package cmd

import (
	"sync/atomic"
	"testing"
	"time"
)

// A reload queued before the shutdown signal must not run after
// shutdown begins (it would resurrect nodes/core during exit).
func TestLifecycleGateReloadAfterShutdown(t *testing.T) {
	var gate lifecycleGate
	var reloads atomic.Int32
	if !gate.reload(func() { reloads.Add(1) }) {
		t.Fatal("reload before shutdown refused")
	}
	gate.shutdown(func() {})
	if gate.reload(func() { reloads.Add(1) }) {
		t.Fatal("reload after shutdown ran")
	}
	if reloads.Load() != 1 {
		t.Fatalf("reloads=%d, want 1", reloads.Load())
	}
}

// Reload and shutdown are mutually exclusive.
func TestLifecycleGateSerializes(t *testing.T) {
	var gate lifecycleGate
	entered := make(chan struct{})
	release := make(chan struct{})
	go gate.reload(func() {
		close(entered)
		<-release
	})
	<-entered
	done := make(chan struct{})
	go func() {
		gate.shutdown(func() {})
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("shutdown ran concurrently with reload")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	<-done
}
