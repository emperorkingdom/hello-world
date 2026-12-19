package node

import (
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
)

// logThrottle rate-limits repeated panel-failure logs. With a 5s
// pull interval and the panel down, the monitor/report tasks
// otherwise emit the same error ~17k times a day per node, burying
// everything else and growing log files. The first failure logs
// immediately; repeats within the window are counted and reported
// on the next emitted line.
type logThrottle struct {
	mu         sync.Mutex
	window     time.Duration
	now        func() time.Time
	last       map[string]time.Time
	suppressed map[string]int
}

func newLogThrottle(window time.Duration) *logThrottle {
	return &logThrottle{
		window:     window,
		now:        time.Now,
		last:       make(map[string]time.Time),
		suppressed: make(map[string]int),
	}
}

// shouldLog reports whether key may log now, and how many repeats
// were suppressed since the last emitted line for key.
func (t *logThrottle) shouldLog(key string) (bool, int) {
	if t == nil {
		return true, 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	if last, ok := t.last[key]; ok && now.Sub(last) < t.window {
		t.suppressed[key]++
		return false, 0
	}
	suppressed := t.suppressed[key]
	t.suppressed[key] = 0
	t.last[key] = now
	return true, suppressed
}

// logPanelFailure logs a panel fetch/report failure — or a local
// apply failure that retries every pull cycle (bad audit rule,
// bad cert, port conflict) — through the controller's throttle
// (nil throttle, e.g. a directly constructed Controller in tests,
// always logs).
func (c *Controller) logPanelFailure(key, tag string, err error, msg string) {
	c.logPanelFailureLevel(key, tag, err, msg, log.ErrorLevel)
}

func (c *Controller) logPanelFailureLevel(key, tag string, err error, msg string, level log.Level) {
	ok, suppressed := c.errThrottle.shouldLog(key)
	if !ok {
		return
	}
	fields := log.Fields{"tag": tag, "err": err}
	if suppressed > 0 {
		fields["suppressed_repeats"] = suppressed
	}
	log.WithFields(fields).Log(level, msg)
}
