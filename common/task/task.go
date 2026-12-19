package task

import (
	"sync"
	"time"
)

type Task struct {
	Interval time.Duration
	Execute  func() error
	access   sync.Mutex
	running  bool
	stop     chan struct{}
}

func (t *Task) GetInterval() time.Duration {
	t.access.Lock()
	defer t.access.Unlock()
	return t.Interval
}

// effectiveInterval floors the wait between executions: a zero or
// sub-second interval (bad panel/config value that slipped past the
// caller's own clamping) must not spin Execute in a tight loop.
func effectiveInterval(d time.Duration) time.Duration {
	switch {
	case d <= 0:
		return time.Minute
	case d < time.Second:
		return time.Second
	default:
		return d
	}
}

func (t *Task) SetInterval(d time.Duration) {
	t.access.Lock()
	t.Interval = d
	t.access.Unlock()
}

func (t *Task) Start(first bool) error {
	t.access.Lock()
	if t.running {
		t.access.Unlock()
		return nil
	}
	t.running = true
	stop := make(chan struct{})
	t.stop = stop
	t.access.Unlock()

	go func() {
		// Capture this run's stop channel: if Execute restarts the task
		// (interval change), this goroutine must exit instead of
		// following the new channel and duplicating the task.
		if first {
			if err := t.Execute(); err != nil {
				t.finish(stop)
				return
			}
		}
		for {
			interval := effectiveInterval(t.GetInterval())
			select {
			case <-time.After(interval):
			case <-stop:
				return
			}
			if err := t.Execute(); err != nil {
				t.finish(stop)
				return
			}
		}
	}()
	return nil
}

// finish marks the task stopped after an Execute error, but only if this
// run is still the current one (it may have been restarted meanwhile).
func (t *Task) finish(stop chan struct{}) {
	t.access.Lock()
	if t.stop == stop && t.running {
		t.running = false
		close(stop)
	}
	t.access.Unlock()
}

func (t *Task) Close() {
	t.access.Lock()
	if t.running {
		t.running = false
		close(t.stop)
	}
	t.access.Unlock()
}
