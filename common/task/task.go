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
			interval := t.GetInterval()
			if interval <= 0 {
				interval = time.Minute
			}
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
