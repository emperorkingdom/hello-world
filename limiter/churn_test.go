package limiter

import (
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/common/counter"
	"github.com/emperorkingdom/hello-world/common/format"
	"github.com/emperorkingdom/hello-world/common/task"
	"github.com/emperorkingdom/hello-world/conf"
)

// TestChurnNoLeak exercises the add/delete cycles a long-running
// node performs (limiter rebuild on node reload, user add/delete,
// online-device drain, counter create/delete, task start/close) and
// checks goroutines and heap do not grow monotonically.
func TestChurnNoLeak(t *testing.T) {
	users := make([]panel.UserInfo, 200)
	for i := range users {
		users[i] = panel.UserInfo{Id: i + 1, Uuid: fmt.Sprintf("uuid-%d", i), DeviceLimit: 2}
	}
	measure := func() (int, uint64) {
		runtime.GC()
		runtime.GC()
		time.Sleep(50 * time.Millisecond)
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return runtime.NumGoroutine(), m.HeapAlloc
	}
	cycle := func() {
		Init()
		for round := 0; round < 200; round++ {
			l := AddLimiter("churn", &conf.LimitConfig{}, users, map[int]int{})
			_ = l.UpdateRule(&panel.Rules{Regexp: []string{`example\.com$`}})
			for i := 0; i < 200; i++ {
				l.CheckLimit(format.UserTag("churn", users[i].Uuid),
					fmt.Sprintf("10.0.0.%d", i%50), true, true)
			}
			l.UpdateUser("churn", users[:50], users[50:100])
			if _, err := l.GetOnlineDevice(); err != nil {
				t.Fatal(err)
			}
			DeleteLimiter("churn")
		}
		tc := counter.NewTrafficCounter()
		for round := 0; round < 200; round++ {
			for i := 0; i < 200; i++ {
				tc.AddUpDown(users[i].Uuid, 100, 200)
			}
			for i := 0; i < 200; i++ {
				tc.Delete(users[i].Uuid)
			}
		}
		for round := 0; round < 2000; round++ {
			tsk := &task.Task{Interval: time.Hour, Execute: func() error { return nil }}
			if err := tsk.Start(false); err != nil {
				t.Fatal(err)
			}
			tsk.Close()
		}
	}
	cycle() // warm up allocator / sync.Pool
	g0, h0 := measure()
	cycle()
	cycle()
	g1, h1 := measure()
	t.Logf("goroutines %d -> %d, heap %d -> %d bytes", g0, g1, h0, h1)
	if g1 > g0+2 {
		t.Fatalf("goroutine growth: %d -> %d", g0, g1)
	}
	if h1 > h0+4<<20 {
		t.Fatalf("heap growth: %d -> %d bytes", h0, h1)
	}
}
