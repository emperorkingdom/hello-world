package node

import (
	"runtime"
	"testing"

	"github.com/emperorkingdom/hello-world/api/panel"
)

// Diagnostic only: GC and allocator noise make heap bytes unsuitable
// for a hard CI threshold. Run alone with -count=1 and -v.
func TestAliveRetention(t *testing.T) {
	if testing.Short() {
		t.Skip("large alive list")
	}
	users := make([]panel.UserInfo, 2750)
	for i := range users {
		users[i].Id = i + 1
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	alive := make(map[int]int, 500000)
	for i := 1; i <= 500000; i++ {
		alive[i] = i % 5
	}
	got := pruneAliveMap(alive, users)
	if len(got) != len(users) {
		t.Fatal(len(got))
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(got)
	runtime.KeepAlive(users)
	t.Logf("retained heap delta: %d bytes", int64(after.HeapAlloc)-int64(before.HeapAlloc))
}
