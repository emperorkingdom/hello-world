package logrotate

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestRotatingWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "v2bx.log")
	w, err := New(path, 100, 0o644)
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

// Same path acquired twice (xray access==error, sing+xray, ...)
// must share one writer; closing one reference keeps it writable.
func TestAcquireDedupRefcount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shared.log")
	a, err := acquire(path, 100, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	b, err := acquire(path, 100, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatal("same path did not dedup")
	}
	line := strings.Repeat("y", 40) + "\n"
	for i := 0; i < 3; i++ {
		a.Write([]byte(line))
		b.Write([]byte(line))
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Write([]byte(line)); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	cur, _ := os.ReadFile(path)
	old, err := os.ReadFile(path + ".1")
	if err != nil {
		t.Fatalf("rotated backup missing: %v", err)
	}
	if len(cur) > 100 || len(old) > 100 {
		t.Fatalf("shared log unbounded: cur=%d old=%d", len(cur), len(old))
	}
	// Re-acquire after full release reopens and appends.
	c, err := acquire(path, 100, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	c.Write([]byte("again\n"))
	c.Close()
	cur, _ = os.ReadFile(path)
	if !strings.Contains(string(cur), "again") {
		t.Fatal("re-acquired writer did not append")
	}
}

// Concurrent writers must not interleave partial lines.
func TestConcurrentWholeLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "conc.log")
	w, err := New(path, 1<<20, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			line := strings.Repeat("z", 99) + "\n"
			for i := 0; i < 100; i++ {
				w.Write([]byte(line))
			}
		}()
	}
	wg.Wait()
	w.Close()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if len(l) != 99 {
			t.Fatalf("interleaved line len=%d", len(l))
		}
	}
}
