package cmd

import (
	"os"
	"path/filepath"
	"strings"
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

func TestRotatingWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "v2bx.log")
	w, err := newRotatingWriter(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Repeat("x", 40) + "\n"
	for i := 0; i < 5; i++ {
		if _, err := w.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	cur, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(path + ".1")
	if err != nil {
		t.Fatalf("rotated backup missing: %v", err)
	}
	if len(cur) > 100 || len(old) > 100 {
		t.Fatalf("log files unbounded: cur=%d old=%d", len(cur), len(old))
	}
	if len(cur)+len(old) == 0 {
		t.Fatal("log content lost")
	}
	// Writing after Close is a no-op, not a panic.
	if _, err := w.Write([]byte("late\n")); err != nil {
		t.Fatal(err)
	}
}
