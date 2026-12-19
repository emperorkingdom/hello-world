package counter

import (
	"sync"
	"sync/atomic"
)

type TrafficCounter struct {
	Counters sync.Map
}

type TrafficStorage struct {
	UpCounter   atomic.Int64
	DownCounter atomic.Int64
}

func NewTrafficCounter() *TrafficCounter {
	return &TrafficCounter{}
}

func (c *TrafficCounter) GetCounter(uuid string) *TrafficStorage {
	if cts, ok := c.Counters.Load(uuid); ok {
		return cts.(*TrafficStorage)
	}
	newStorage := &TrafficStorage{}
	if cts, loaded := c.Counters.LoadOrStore(uuid, newStorage); loaded {
		return cts.(*TrafficStorage)
	}
	return newStorage
}

func (c *TrafficCounter) GetUpCount(uuid string) int64 {
	if cts, ok := c.Counters.Load(uuid); ok {
		return cts.(*TrafficStorage).UpCounter.Load()
	}
	return 0
}

func (c *TrafficCounter) GetDownCount(uuid string) int64 {
	if cts, ok := c.Counters.Load(uuid); ok {
		return cts.(*TrafficStorage).DownCounter.Load()
	}
	return 0
}

func (c *TrafficCounter) Len() int {
	length := 0
	c.Counters.Range(func(_, _ interface{}) bool {
		length++
		return true
	})
	return length
}

func (c *TrafficCounter) Reset(uuid string) {
	if cts, ok := c.Counters.Load(uuid); ok {
		s := cts.(*TrafficStorage)
		s.UpCounter.Swap(0)
		s.DownCounter.Swap(0)
	}
}

// Drain atomically takes the accumulated traffic, leaving zero behind.
// Bytes counted concurrently are either included or remain for next time;
// nothing is lost between reading and resetting.
func (s *TrafficStorage) Drain() (up, down int64) {
	return s.UpCounter.Swap(0), s.DownCounter.Swap(0)
}

// DrainAbove drains only if the total exceeds minBytes; otherwise the
// amounts are put back so small traffic keeps accumulating.
func (s *TrafficStorage) DrainAbove(minBytes int64) (up, down int64, ok bool) {
	up, down = s.Drain()
	if up+down <= minBytes {
		if up != 0 {
			s.UpCounter.Add(up)
		}
		if down != 0 {
			s.DownCounter.Add(down)
		}
		return 0, 0, false
	}
	return up, down, true
}

func (c *TrafficCounter) Delete(uuid string) {
	c.Counters.Delete(uuid)
}

func (c *TrafficCounter) Rx(uuid string, n int) {
	cts := c.GetCounter(uuid)
	cts.DownCounter.Add(int64(n))
}

func (c *TrafficCounter) Tx(uuid string, n int) {
	cts := c.GetCounter(uuid)
	cts.UpCounter.Add(int64(n))
}

// AddUpDown adds both directions with a single counter lookup
// (hy2 LogTraffic calls this per chunk).
func (c *TrafficCounter) AddUpDown(uuid string, up, down int64) {
	cts := c.GetCounter(uuid)
	if up != 0 {
		cts.UpCounter.Add(up)
	}
	if down != 0 {
		cts.DownCounter.Add(down)
	}
}
