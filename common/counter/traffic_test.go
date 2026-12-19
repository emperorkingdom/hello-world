package counter

import (
	"sync"
	"testing"
)

func TestDrainAbovePutsBack(t *testing.T) {
	s := &TrafficStorage{}
	s.UpCounter.Add(10)
	s.DownCounter.Add(5)
	if _, _, ok := s.DrainAbove(100); ok {
		t.Fatal("should not drain below threshold")
	}
	if s.UpCounter.Load() != 10 || s.DownCounter.Load() != 5 {
		t.Fatal("amounts not put back")
	}
	up, down, ok := s.DrainAbove(10)
	if !ok || up != 10 || down != 5 {
		t.Fatalf("drain = %d %d %v", up, down, ok)
	}
	if s.UpCounter.Load() != 0 {
		t.Fatal("not drained")
	}
}

func TestDrainConcurrentNoLoss(t *testing.T) {
	s := &TrafficStorage{}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10000; j++ {
				s.UpCounter.Add(1)
			}
		}()
	}
	var total int64
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
loop:
	for {
		select {
		case <-done:
			break loop
		default:
			up, _ := s.Drain()
			total += up
		}
	}
	up, _ := s.Drain()
	total += up
	if total != 80000 {
		t.Fatalf("total %d want 80000", total)
	}
}
