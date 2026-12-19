package limiter

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/common/format"
	"github.com/emperorkingdom/hello-world/conf"
)

// Concurrent first connections of one user must all share a single
// speed bucket. Previously each racer created and stored its own
// bucket and kept using it, multiplying the effective rate by the
// number of racing connections.
func TestCheckLimitConcurrentSameBucket(t *testing.T) {
	Init()
	users := []panel.UserInfo{{Id: 1, Uuid: "u1", SpeedLimit: 8}}
	l := AddLimiter("tag", &conf.LimitConfig{}, users, map[int]int{})
	taguuid := format.UserTag("tag", "u1")

	const n = 64
	buckets := make([]interface{}, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			b, reject := l.CheckLimit(taguuid, "1.2.3.4", true, false)
			if reject || b == nil {
				t.Errorf("reject=%v bucket=%v", reject, b)
				return
			}
			buckets[i] = b
		}(i)
	}
	close(start)
	wg.Wait()
	for i := 1; i < n; i++ {
		if buckets[i] != buckets[0] {
			t.Fatalf("connection %d got a different bucket: rate limit multiplied", i)
		}
	}
}

// CheckLimit racing the online drain and user deletion must not
// lose IPs into orphaned maps or race. Run with -race.
func TestCheckLimitOnlineDrainRace(t *testing.T) {
	Init()
	users := make([]panel.UserInfo, 20)
	for i := range users {
		users[i] = panel.UserInfo{Id: i + 1, Uuid: fmt.Sprintf("u%d", i), DeviceLimit: 100}
	}
	l := AddLimiter("tag", &conf.LimitConfig{}, users, map[int]int{})

	var wg sync.WaitGroup
	stop := make(chan struct{})
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				u := users[(w+i)%len(users)]
				l.CheckLimit(format.UserTag("tag", u.Uuid),
					fmt.Sprintf("10.0.%d.%d", w, i%64), true, true)
			}
		}(w)
	}
	for i := 0; i < 200; i++ {
		if _, err := l.GetOnlineDevice(); err != nil {
			t.Fatal(err)
		}
		l.UpdateUser("tag", users[:5], users[5:10])
		l.UpdateUser("tag", users[5:10], users[:5])
	}
	close(stop)
	wg.Wait()

	// After the churn, a fresh connection's IP must be reported by
	// the next drain (not lost in an orphaned map).
	l.UpdateUser("tag", users, nil)
	if _, reject := l.CheckLimit(format.UserTag("tag", "u0"), "9.9.9.9", true, true); reject {
		t.Fatal("fresh connection rejected after churn")
	}
	online, err := l.GetOnlineDevice()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, o := range *online {
		if o.UID == 1 && o.IP == "9.9.9.9" {
			found = true
		}
	}
	if !found {
		t.Fatalf("online=%v, missing uid1 9.9.9.9", *online)
	}
}

// The node-level LimitConfig.DeviceLimit must cap users whose
// panel device_limit is 0 (unlimited) or larger than the node cap.
func TestNodeDeviceLimitApplies(t *testing.T) {
	Init()
	users := []panel.UserInfo{
		{Id: 1, Uuid: "unlimited"},
		{Id: 2, Uuid: "panel5", DeviceLimit: 5},
		{Id: 3, Uuid: "panel1", DeviceLimit: 1},
	}
	l := AddLimiter("tag", &conf.LimitConfig{IPLimit: 2}, users, map[int]int{})

	for _, uuid := range []string{"unlimited", "panel5"} {
		taguuid := format.UserTag("tag", uuid)
		if _, reject := l.CheckLimit(taguuid, "1.1.1.1", true, true); reject {
			t.Fatalf("%s first IP rejected", uuid)
		}
		if _, reject := l.CheckLimit(taguuid, "2.2.2.2", true, true); reject {
			t.Fatalf("%s second IP rejected", uuid)
		}
		if _, reject := l.CheckLimit(taguuid, "3.3.3.3", true, true); !reject {
			t.Fatalf("%s third IP accepted over node device limit 2", uuid)
		}
	}
	// Per-user limit below the node cap still wins.
	taguuid := format.UserTag("tag", "panel1")
	if _, reject := l.CheckLimit(taguuid, "1.1.1.1", true, true); reject {
		t.Fatal("panel1 first IP rejected")
	}
	if _, reject := l.CheckLimit(taguuid, "2.2.2.2", true, true); !reject {
		t.Fatal("panel1 second IP accepted over per-user limit 1")
	}
}

// Two users behind one NAT address: each must keep its own
// previous-cycle online entry, so reconnecting from the same IP is
// not rejected by the cross-node alive count.
func TestOldOnlineSharedIPPerUser(t *testing.T) {
	Init()
	users := []panel.UserInfo{
		{Id: 1, Uuid: "u1", DeviceLimit: 1},
		{Id: 2, Uuid: "u2", DeviceLimit: 1},
	}
	// Seed old-online entries through a real drain with alive=0.
	l2 := AddLimiter("tag2", &conf.LimitConfig{}, users, map[int]int{})
	for _, uuid := range []string{"u1", "u2"} {
		if _, reject := l2.CheckLimit(format.UserTag("tag2", uuid), "5.5.5.5", true, true); reject {
			t.Fatalf("%s first connect rejected", uuid)
		}
	}
	if _, err := l2.GetOnlineDevice(); err != nil {
		t.Fatal(err)
	}
	// Next cycle the panel reports alive=1 for both (the shared IP).
	l2.SetAliveList(map[int]int{1: 1, 2: 1})
	for _, uuid := range []string{"u1", "u2"} {
		if _, reject := l2.CheckLimit(format.UserTag("tag2", uuid), "5.5.5.5", true, true); reject {
			t.Fatalf("%s reconnect from same IP rejected: old-online entry overwritten by other user", uuid)
		}
	}
}

// A dynamic-only limit must be visible to SpeedLimitApplies and
// applying it must drop the cached bucket so hy2 recreates it.
func TestDynamicLimitAppliesAndDropsBucket(t *testing.T) {
	Init()
	users := []panel.UserInfo{{Id: 1, Uuid: "u1"}}
	l := AddLimiter("tag", &conf.LimitConfig{}, users, map[int]int{})
	taguuid := format.UserTag("tag", "u1")
	if l.SpeedLimitApplies(taguuid) {
		t.Fatal("no limit configured but SpeedLimitApplies=true")
	}
	if err := l.UpdateDynamicSpeedLimit("tag", "u1", 1, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if !l.SpeedLimitApplies(taguuid) {
		t.Fatal("dynamic limit not visible to SpeedLimitApplies")
	}
	b, reject := l.CheckLimit(taguuid, "", false, false)
	if reject || b == nil {
		t.Fatalf("bucket=%v reject=%v", b, reject)
	}
	// Re-applying (new rate) drops the cached bucket.
	if err := l.UpdateDynamicSpeedLimit("tag", "u1", 2, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.SpeedLimiter.Load(taguuid); ok {
		t.Fatal("cached bucket not dropped on dynamic limit change")
	}
}
