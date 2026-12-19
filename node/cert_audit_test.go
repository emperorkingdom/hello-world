package node

import (
	"os"
	"path/filepath"
	"testing"
)

// writeFileAtomic must tighten permissions of a pre-existing
// world-readable key file (os.WriteFile's perm is ignored then).
func TestWriteFileAtomicFixesPerms(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "key.pem")
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(p, []byte("new-key"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("perm=%o, want 600", info.Mode().Perm())
	}
	data, _ := os.ReadFile(p)
	if string(data) != "new-key" {
		t.Fatalf("data=%q", data)
	}
	// No temp files left behind.
	entries, _ := os.ReadDir(filepath.Dir(p))
	if len(entries) != 1 {
		t.Fatalf("entries=%v", entries)
	}
}
