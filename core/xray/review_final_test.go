package xray

import (
	"fmt"
	"testing"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/common/counter"
	"github.com/emperorkingdom/hello-world/common/format"
	"github.com/emperorkingdom/hello-world/core/xray/app/dispatcher"
)

// Match drainTrafficToPending followed by removal. Only in-memory counters
// are used, with no live inbound, outbound or Xray server.
func TestReviewLastBytes(t *testing.T) {
	for _, tc := range []struct {
		action string
		min    int64
	}{{"user", 0}, {"user", 1024}, {"node", 0}, {"node", 1024}} {
		t.Run(fmt.Sprintf("%s-threshold-%d", tc.action, tc.min), func(t *testing.T) {
			tag := "review"
			key := format.UserTag(tag, "demo")
			d := &dispatcher.DefaultDispatcher{}
			tcounters := counter.NewTrafficCounter()
			tcounters.GetCounter(key).UpCounter.Store(512)
			d.Counter.Store(tag, tcounters)
			x := &Xray{dispatcher: d, users: &UserMap{uidMap: map[string]int{key: 7}}, nodeReportMinTrafficBytes: map[string]int64{tag: tc.min}}
			drain := func(final bool) int64 {
				t.Helper()
				var rows []panel.UserTraffic
				var err error
				if final {
					var ids map[int]bool
					if tc.action == "user" {
						ids = map[int]bool{7: true}
					}
					rows, err = x.DrainFinalTraffic(tag, ids)
				} else {
					rows, err = x.GetUserTrafficSlice(tag, true)
				}
				if err != nil {
					t.Fatal(err)
				}
				var n int64
				for _, row := range rows {
					n += row.Upload + row.Download
				}
				return n
			}
			regular := drain(false)
			if tc.min > 0 && regular != 0 {
				t.Fatal("periodic drain lost its threshold")
			}
			before := regular + drain(true)
			var err error
			if tc.action == "node" {
				err = x.DelNode(tag)
			} else {
				err = x.DelUsers([]panel.UserInfo{{Id: 7, Uuid: "demo"}}, tag, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			after := drain(false)
			if before+after != 512 {
				t.Errorf("512 bytes accumulated, readable before removal=%d, after=%d", before, after)
			}
		})
	}
}

func TestReviewSelectiveFinalDrain(t *testing.T) {
	const tag = "final"
	d := &dispatcher.DefaultDispatcher{}
	counters := counter.NewTrafficCounter()
	d.Counter.Store(tag, counters)
	ids := map[string]int{}
	for id, name := range map[int]string{7: "old", 8: "stay"} {
		key := format.UserTag(tag, name)
		ids[key] = id
		counters.GetCounter(key).DownCounter.Store(512)
	}
	x := &Xray{dispatcher: d, users: &UserMap{uidMap: ids}, nodeReportMinTrafficBytes: map[string]int64{tag: 1024}}
	removed, err := x.DrainFinalTraffic(tag, map[int]bool{7: true})
	if err != nil || len(removed) != 1 || removed[0].UID != 7 || removed[0].Download != 512 {
		t.Fatalf("removed=%v err=%v", removed, err)
	}
	retained, err := x.DrainFinalTraffic(tag, nil)
	if err != nil || len(retained) != 1 || retained[0].UID != 8 || retained[0].Download != 512 {
		t.Fatalf("retained=%v err=%v", retained, err)
	}
}
