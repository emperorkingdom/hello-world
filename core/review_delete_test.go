package core

import (
	"fmt"
	"testing"
)

type reviewDeleteCore struct {
	fakeCore
	calls int
	live  bool
}

func (c *reviewDeleteCore) DelNode(string) error {
	c.calls++
	if c.calls == 1 {
		return fmt.Errorf("transient delete error")
	}
	c.live = false
	return nil
}

func TestReviewDeleteRetry(t *testing.T) {
	var s Selector
	f := &reviewDeleteCore{live: true}
	s.nodes.Store("test", f)
	if s.DelNode("test") == nil {
		t.Fatal("missing initial error")
	}
	if err := s.DelNode("test"); err != nil {
		t.Fatal(err)
	}
	if f.live {
		t.Fatalf("retry returned success but node still live, underlying delete calls=%d, want 2", f.calls)
	}
}
