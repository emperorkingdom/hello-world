package task

import (
	"log"
	"testing"
	"time"
)

func TestTask(t *testing.T) {
	ts := Task{Execute: func() error {
		log.Println("q")
		return nil
	}, Interval: time.Second}
	ts.Start(false)
}

func TestEffectiveIntervalFloor(t *testing.T) {
	cases := []struct{ in, want time.Duration }{
		{0, time.Minute},
		{-time.Second, time.Minute},
		{time.Millisecond, time.Second},
		{time.Second, time.Second},
		{5 * time.Second, 5 * time.Second},
		{24 * time.Hour, 24 * time.Hour},
	}
	for _, c := range cases {
		if got := effectiveInterval(c.in); got != c.want {
			t.Errorf("effectiveInterval(%v)=%v, want %v", c.in, got, c.want)
		}
	}
}
