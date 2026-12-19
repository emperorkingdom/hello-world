package cmd

import (
	"os"
	"path/filepath"
	"sync"
)

// defaultLogMaxBytes caps a file log (Log.Output) at 100MiB with one
// rotated backup (path + ".1"), so worst-case disk use is ~200MiB
// instead of growing until the disk fills and cert renewal / DNS /
// geo writes start failing. Stdout (journald) is unaffected.
const defaultLogMaxBytes = 100 << 20

type rotatingWriter struct {
	mu      sync.Mutex
	path    string
	maxSize int64
	size    int64
	f       *os.File
}

func newRotatingWriter(path string, maxSize int64) (*rotatingWriter, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	w := &rotatingWriter{path: path, maxSize: maxSize}
	if err := w.open(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *rotatingWriter) open() error {
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	w.f = f
	w.size = 0
	if st, err := f.Stat(); err == nil {
		w.size = st.Size()
	}
	return nil
}

func (w *rotatingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return len(p), nil
	}
	if w.maxSize > 0 && w.size > 0 && w.size+int64(len(p)) > w.maxSize {
		w.rotateLocked()
	}
	n, err := w.f.Write(p)
	w.size += int64(n)
	return n, err
}

// rotateLocked renames the current file to path+".1" (replacing any
// previous backup) and opens a fresh file. On any failure it keeps
// writing to the current file and resets the size counter so a
// broken rotation (read-only directory, full disk) is retried only
// after another maxSize of log, not on every line.
func (w *rotatingWriter) rotateLocked() {
	_ = w.f.Close()
	if err := os.Rename(w.path, w.path+".1"); err != nil {
		// Reopen the original file and keep going.
		if err := w.open(); err != nil {
			// Nowhere to write: fall back to stderr rather than
			// silently discarding every later log line.
			w.f = os.Stderr
			w.size = 0
		} else {
			w.size = 0
		}
		return
	}
	if err := w.open(); err != nil {
		w.f = os.Stderr
		w.size = 0
	}
}

func (w *rotatingWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil || w.f == os.Stderr {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}
