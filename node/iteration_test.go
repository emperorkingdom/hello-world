package node

import (
	"fmt"
	"math"
	"net/http"
	"testing"

	"github.com/emperorkingdom/hello-world/api/panel"
)

func BenchmarkSyncDiff(b *testing.B) {
	for _, mode := range []string{"same", "tail", "rotation"} {
		b.Run(mode, func(b *testing.B) {
			old := make([]panel.UserInfo, 2750)
			for i := range old {
				old[i] = panel.UserInfo{Id: i + 1, Uuid: fmt.Sprintf("00000000-0000-4000-8000-%012x", i+1)}
			}
			next := append([]panel.UserInfo(nil), old...)
			switch mode {
			case "tail":
				next[len(next)-1].SpeedLimit = 10
			case "rotation":
				next = append(next[1:], next[0])
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				compareUserList(old, next)
			}
		})
	}
}

func BenchmarkTrafficQueue(b *testing.B) {
	rows := make([]panel.UserTraffic, 2750)
	for i := range rows {
		rows[i] = panel.UserTraffic{UID: i + 1, Upload: 100}
	}
	var c Controller
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if len(c.takeTraffic(rows).Waiting) != len(rows) {
			b.Fatal("lost rows")
		}
	}
}

func TestRevocationOnFailedReload(t *testing.T) {
	c, f := reviewSetup(t, func(ep string, w http.ResponseWriter, r *http.Request) {
		switch ep {
		case "user":
			fmt.Fprint(w, `{"users":[]}`)
		case "config":
			fmt.Fprint(w, reviewNewNode)
		case "alivelist":
			fmt.Fprint(w, `{"alive":{}}`)
		}
	})
	f.failNodeOnce = true
	if err := c.nodeInfoMonitor(); err != nil {
		t.Fatal(err)
	}
	if !f.live || f.members[7] || len(c.userList) != 0 {
		t.Fatal("expired user retained after listener rollback")
	}
	if _, reject := c.limiter.CheckLimit(c.tag+"|demo", "", true, false); !reject {
		t.Fatal("limiter retained expired user")
	}
}

func TestPendingTrafficOverflow(t *testing.T) {
	rows := mergeTraffic([]panel.UserTraffic{{UID: 2, Upload: math.MaxInt64, Download: 7}}, []panel.UserTraffic{{UID: 2, Upload: 1, Download: -8}})
	if rows[0].Upload != math.MaxInt64 || rows[0].Download != 7 {
		t.Fatal(rows)
	}
}

func TestRollbackRetainsOnlyCurrentIdentities(t *testing.T) {
	old := []panel.UserInfo{{Id: 1, Uuid: "a"}, {Id: 2, Uuid: "b"}, {Id: 3, Uuid: "c"}}
	next := []panel.UserInfo{{Id: 2, Uuid: "b", DeviceLimit: 2}, {Id: 4, Uuid: "a"}, {Id: 3, Uuid: "rotated"}}
	kept := retainedUsers(old, next)
	if len(kept) != 1 || kept[0] != next[0] {
		t.Fatal(kept)
	}
	if retainedUsers(old, nil) == nil {
		t.Fatal("complete revocation became 304")
	}
}

func TestTrafficQueueOwnsRetryRows(t *testing.T) {
	rows := []panel.UserTraffic{{UID: 7, Upload: 42}}
	var c Controller
	q := c.takeTraffic(rows)
	rows[0].Upload = 99
	if q.Waiting[0].Upload != 42 {
		t.Fatal("detached retry payload changed")
	}
}
