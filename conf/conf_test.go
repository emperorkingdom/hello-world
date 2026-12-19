package conf

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestConf_LoadFromPath(t *testing.T) {
	c := New()
	if err := c.LoadFromPath("../example/config.json"); err != nil {
		t.Fatal(err)
	}
	if len(c.NodeConfig) != 1 || len(c.CoresConfig) != 1 {
		t.Fatalf("cores=%d nodes=%d", len(c.CoresConfig), len(c.NodeConfig))
	}
}

// Regression: this test used to end in select{} and hang the whole
// conf test package forever. It now verifies a real reload fires
// after the debounce, with a bounded wait.
func TestConf_Watch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	body := []byte(`{"Cores":[{"Type":"sing"}],"Nodes":[{"NodeID":1,"NodeType":"vless"}]}`)
	if err := os.WriteFile(path, body, 0644); err != nil {
		t.Fatal(err)
	}
	c := New()
	if err := c.LoadFromPath(path); err != nil {
		t.Fatal(err)
	}
	reloaded := make(chan struct{}, 1)
	if err := c.Watch(path, "", "", func() {
		select {
		case reloaded <- struct{}{}:
		default:
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0644); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reloaded:
	case <-time.After(15 * time.Second):
		t.Fatal("watch reload did not fire")
	}
}

// Regression: if the config directory itself is replaced (rename
// old dir away, create a new one with a fresh config — what
// config-management tools do), fsnotify keeps watching the old
// inode and every later edit was silently missed. The watcher
// must notice the identity change, re-add the directory and fire
// a reload for the possibly-missed change.
func TestConf_WatchDirReplaced(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "cfg")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.json")
	body := []byte(`{"Cores":[{"Type":"sing"}],"Nodes":[{"NodeID":1,"NodeType":"vless"}]}`)
	if err := os.WriteFile(path, body, 0644); err != nil {
		t.Fatal(err)
	}
	c := New()
	if err := c.LoadFromPath(path); err != nil {
		t.Fatal(err)
	}
	reloaded := make(chan struct{}, 4)
	if err := c.Watch(path, "", "", func() {
		select {
		case reloaded <- struct{}{}:
		default:
		}
	}); err != nil {
		t.Fatal(err)
	}
	// Replace the whole directory.
	if err := os.Rename(dir, filepath.Join(base, "cfg-old")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0644); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reloaded:
	case <-time.After(20 * time.Second):
		t.Fatal("watch did not fire after config dir replaced")
	}
	// And a later edit in the new directory must also be seen.
	if err := os.WriteFile(path, body, 0644); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reloaded:
	case <-time.After(20 * time.Second):
		t.Fatal("watch did not fire for edit in replaced dir")
	}
}
