package panel

import (
	"math"
	"testing"
	"time"
)

func TestNormalizePanelInterval(t *testing.T) {
	cases := []struct {
		in   time.Duration
		want time.Duration
	}{
		{0, DefaultPanelInterval},
		{-time.Second, DefaultPanelInterval},
		{time.Millisecond, MinPanelInterval},
		{time.Second, MinPanelInterval},
		{4 * time.Second, MinPanelInterval},
		{MinPanelInterval, MinPanelInterval},
		{60 * time.Second, 60 * time.Second},
		{MaxPanelInterval, MaxPanelInterval},
		{MaxPanelInterval + time.Hour, MaxPanelInterval},
	}
	for _, c := range cases {
		if got := NormalizePanelInterval(c.in); got != c.want {
			t.Errorf("NormalizePanelInterval(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestIntervalToTime(t *testing.T) {
	cases := []struct {
		in   interface{}
		want time.Duration
	}{
		{nil, 0},
		{0, 0},
		{-5, 0},
		{60, 60 * time.Second},
		{int64(90), 90 * time.Second},
		{uint64(30), 30 * time.Second},
		{1.0, time.Second},
		{0.5, 500 * time.Millisecond},
		{"45", 45 * time.Second},
		{" 45 ", 45 * time.Second},
		{"0", 0},
		{"-3", 0},
		{"abc", 0},
		{"", 0},
		{true, 0},
		{math.NaN(), 0},
		{math.Inf(1), MaxPanelInterval},
		{1e12, MaxPanelInterval}, // huge: cap, don't overflow
		{"99999999999999999999", MaxPanelInterval}, // Atoi overflow path
		{int64(math.MaxInt64), MaxPanelInterval},
	}
	for _, c := range cases {
		if got := intervalToTime(c.in); got != c.want {
			t.Errorf("intervalToTime(%#v) = %v, want %v", c.in, got, c.want)
		}
	}
}

// End to end: whatever the panel sends, the effective pull/push
// interval is never below the floor.
func TestPanelIntervalFloorEndToEnd(t *testing.T) {
	for _, in := range []interface{}{nil, 0, 1, "1", 0.1, -10, "junk"} {
		if got := NormalizePanelInterval(intervalToTime(in)); got < MinPanelInterval {
			t.Errorf("input %#v: effective interval %v below floor %v", in, got, MinPanelInterval)
		}
	}
}
