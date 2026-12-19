package task

import (
	"fmt"
	"runtime/debug"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
)

type Task struct {
	Interval time.Duration
	Execute  func() error
	access   sync.Mutex
	running  bool
	stop     chan struct{}
	wake     chan struct{}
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
	case d > 7*24*time.Hour:
		// Cap absurd values: a multi-year interval would
		// effectively disable the task (and overflow timers).
		return 7 * 24 * time.Hour
	default:
		return d
	}
}

func (t *Task) SetInterval(d time.Duration) {
	t.access.Lock()
	t.Interval = d
	wake := t.wake
	t.access.Unlock()
	// Wake the run loop so the new interval applies now instead
	// of after the old one elapses (shrinking a 24h cert-renewal
	// or a long panel interval otherwise took effect a day late
	// unless the caller also restarted the task).
	if wake != nil {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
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
	wake := make(chan struct{}, 1)
	t.wake = wake
	t.access.Unlock()

	go func() {
		// Capture this run's stop channel: if Execute restarts the task
		// (interval change), this goroutine must exit instead of
		// following the new channel and duplicating the task.
		if first {
			if err := t.execute(); err != nil {
				t.finish(stop)
				return
			}
		}
		for {
			interval := effectiveInterval(t.GetInterval())
			timer := time.NewTimer(interval)
			select {
			case <-timer.C:
			case <-wake:
				// Interval changed: recompute and restart
				// the wait with the new interval.
				timer.Stop()
				continue
			case <-stop:
				timer.Stop()
				return
			}
			if err := t.execute(); err != nil {
				t.finish(stop)
				return
			}
		}
	}()
	return nil
}

// execute runs Execute with panic recovery. These tasks drive node
// sync, traffic reporting and cert renewal for every node in the
// process: a panic from malformed panel data or a core bug in one
// node's cycle must not crash the whole process and drop every
// other node. The panic is logged (stack at debug level to avoid
// flooding the log if it repeats every cycle) and treated as a
// nil error so the task keeps its schedule and retries next cycle.
func (t *Task) execute() (err error) {
	defer func() {
		if r := recover(); r != nil {
			log.WithField("panic", fmt.Sprint(r)).
				Error("periodic task panicked, recovered; will retry next cycle")
			log.Debugf("periodic task panic stack:\n%s", debug.Stack())
			err = nil
		}
	}()
	if t.Execute == nil {
		return nil
	}
	return t.Execute()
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
