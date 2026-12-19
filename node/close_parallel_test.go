package node

import (
	"fmt"
	"testing"
	"time"

	"github.com/emperorkingdom/hello-world/conf"
	"github.com/emperorkingdom/hello-world/limiter"
)

type slowDelCore struct {
	fakeCore
	delay time.Duration
}

func (s *slowDelCore) DelNode(string) error {
	time.Sleep(s.delay)
	s.delNode.Add(1)
	return nil
}

// Node.Close closes controllers concurrently: sequentially, a dead
// panel made shutdown take ~20s per node and exceed systemd's stop
// timeout with only a handful of nodes.
func TestNodeCloseParallel(t *testing.T) {
	limiter.Init()
	core := &slowDelCore{delay: 300 * time.Millisecond}
	n := &Node{}
	for i := 0; i < 6; i++ {
		n.controllers = append(n.controllers, &Controller{
			server:  core,
			Options: &conf.Options{},
			tag:     fmt.Sprintf("node-%d", i),
		})
	}
	start := time.Now()
	n.Close()
	elapsed := time.Since(start)
	if core.delNode.Load() != 6 {
		t.Fatalf("DelNode calls=%d, want 6", core.delNode.Load())
	}
	if elapsed > 1200*time.Millisecond {
		t.Fatalf("Close took %v; controllers not closed concurrently", elapsed)
	}
	if n.controllers != nil {
		t.Fatal("controllers not cleared")
	}
}

// Single-source merge returns the map without copying (100k-user
// report cycles), but duplicates/over-cap still go through dedup.
func TestMergeOnlineMapsFastPath(t *testing.T) {
	m := map[int][]string{1: {"1.1.1.1"}, 2: {"2.2.2.2", "3.3.3.3"}}
	out := mergeOnlineMaps(nil, m)
	if len(out) != 2 || len(out[2]) != 2 {
		t.Fatalf("fast path changed content: %v", out)
	}
	// Mutating the result mutates the source: same map, no copy.
	out[3] = []string{"4.4.4.4"}
	if _, ok := m[3]; !ok {
		t.Fatal("expected single-source merge to reuse the map")
	}
	dup := map[int][]string{1: {"1.1.1.1", "1.1.1.1"}}
	if got := mergeOnlineMaps(dup); len(got[1]) != 1 {
		t.Fatalf("duplicate IPs not deduped: %v", got)
	}
}

func BenchmarkMergeOnlineMaps100k(b *testing.B) {
	m := make(map[int][]string, 100000)
	for i := 0; i < 100000; i++ {
		m[i] = []string{"1.2.3.4"}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = mergeOnlineMaps(nil, m)
	}
}
