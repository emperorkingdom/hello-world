package logrotate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReviewSharedWriter(t *testing.T) {
	for _, mode := range []string{"direct", "linked-directory"} {
		t.Run(mode, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if mode == "linked-directory" {
				link := filepath.Join(t.TempDir(), "logdir")
				if err := os.Symlink(dir, link); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
				dir = link
			}
			file := filepath.Join(dir, "service.log")
			a, err := acquire(file, 100, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			b, err := acquire(file, 100, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			if a != b {
				t.Error("one new file opened twice has two independent rotating writers")
			}
		})
	}
}
