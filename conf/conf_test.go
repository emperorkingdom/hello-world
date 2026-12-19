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
