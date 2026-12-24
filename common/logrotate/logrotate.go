// Package logrotate provides a size-capped rotating file writer
// shared by the top-level log, the xray access/error logs and the
// sing log. Writers are deduplicated by resolved path with
// reference counting: access==error, several cores, or sing and
// xray pointing at the same file must share one writer, otherwise
// two writers counting independently would rename the file out
// from under each other.
package logrotate

import (
	"os"
	"path/filepath"
	"sync"
)

// DefaultMaxBytes caps a file log at 100MiB with one rotated
// backup (path + ".1"), so worst-case disk use per file is
// ~200MiB instead of growing until the disk fills and cert
// renewal / DNS / geo writes start failing.
const DefaultMaxBytes = 100 << 20

var (
	registryMu sync.Mutex
	registry   = make(map[string]*Writer)
)

// Acquire returns the shared rotating writer for path, creating
// and opening it on first use. Each Acquire must be paired with
// Writer.Close; the file is closed when the last reference goes
// away. perm applies only when the file is first created (the
// first acquirer's perm wins for a shared path).
func Acquire(path string, perm os.FileMode) (*Writer, error) {
	return acquire(path, DefaultMaxBytes, perm)
}

func acquire(path string, maxSize int64, perm os.FileMode) (*Writer, error) {
	resolved := resolvePath(path)
	registryMu.Lock()
	defer registryMu.Unlock()
	if w, ok := registry[resolved]; ok {
		w.mu.Lock()
		w.refs++
		w.mu.Unlock()
		return w, nil
	}
	w, err := New(resolved, maxSize, perm)
	if err != nil {
		return nil, err
	}
	w.refs = 1
	w.registered = resolved
	registry[resolved] = w
	return w, nil
}

// resolvePath canonicalizes path for dedup and rotation: absolute,
// with symlinks evaluated when the file exists so rotation
// renames the real target instead of replacing the symlink with a
// regular file (after which the target would never be written
// again).
func resolvePath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		if abs, err := filepath.Abs(resolved); err == nil {
			return abs
		}
		return resolved
	}
	// The log may not exist yet. Resolve the nearest existing parent
	// so the registry key is unchanged after New creates the file.
	if abs, err := filepath.Abs(path); err == nil {
		dir, suffix := filepath.Dir(abs), filepath.Base(abs)
		for {
			if parent, err := filepath.EvalSymlinks(dir); err == nil {
				return filepath.Join(parent, suffix)
			}
			if filepath.Dir(dir) == dir {
				break
			}
			suffix = filepath.Join(filepath.Base(dir), suffix)
			dir = filepath.Dir(dir)
		}
		return abs
	}
	return path
}

type Writer struct {
	mu         sync.Mutex
	path       string
	maxSize    int64
	perm       os.FileMode
	size       int64
	f          *os.File
	refs       int
	registered string // registry key, "" if not registered
}

// New creates an unregistered rotating writer (tests, one-off
// use). Production callers should use Acquire.
func New(path string, maxSize int64, perm os.FileMode) (*Writer, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	w := &Writer{path: path, maxSize: maxSize, perm: perm}
	if err := w.open(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *Writer) open() error {
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, w.perm)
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

func (w *Writer) Write(p []byte) (int, error) {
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

// rotateLocked renames the current file to path+".1" (replacing
// any previous backup) and opens a fresh file, all under the
// write mutex so no line is lost and no fd is left pointing at
// the rotated inode. On failure it keeps writing to the current
// file and resets the size counter so a broken rotation
// (read-only directory, full disk) is retried only after another
// maxSize of log, not on every line.
func (w *Writer) rotateLocked() {
	if w.f != os.Stderr {
		_ = w.f.Close()
	}
	if err := os.Rename(w.path, w.path+".1"); err != nil {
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

// Close drops one reference; the underlying file is closed (and
// the registry entry removed) when the last reference goes away.
// Unregistered writers close immediately.
func (w *Writer) Close() error {
	registryMu.Lock()
	w.mu.Lock()
	if w.refs > 0 {
		w.refs--
	}
	last := w.refs == 0
	if last && w.registered != "" {
		delete(registry, w.registered)
		w.registered = ""
	}
	var err error
	if last {
		if w.f != nil && w.f != os.Stderr {
			err = w.f.Close()
		}
		w.f = nil
	}
	w.mu.Unlock()
	registryMu.Unlock()
	return err
}
