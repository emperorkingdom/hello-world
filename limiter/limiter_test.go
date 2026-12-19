package limiter

import (
	"testing"
	"time"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/common/format"
	"github.com/emperorkingdom/hello-world/conf"
)

// After a dynamic speed limit expires, a user with no static limit
// must keep working instead of being rejected forever.
func TestCheckLimitDynamicExpiryKeepsUser(t *testing.T) {
	Init()
	users := []panel.UserInfo{{Id: 1, Uuid: "u1"}}
	l := AddLimiter("tag", &conf.LimitConfig{}, users, map[int]int{})
	taguuid := format.UserTag("tag", "u1")
	v, _ := l.UserLimitInfo.Load(taguuid)
	info := v.(*UserLimitInfo)
	info.DynamicSpeedLimit = 1
	info.ExpireTime = time.Now().Add(-time.Minute).Unix()

	if _, reject := l.CheckLimit(taguuid, "1.2.3.4", true, true); reject {
		t.Fatal("rejected on first check after dynamic expiry")
	}
	if _, reject := l.CheckLimit(taguuid, "1.2.3.4", true, true); reject {
		t.Fatal("rejected on second check: user entry was deleted")
	}
}

// Changing the effective rate must replace the bucket.
func TestCheckLimitBucketRateChange(t *testing.T) {
	Init()
	users := []panel.UserInfo{{Id: 1, Uuid: "u1", SpeedLimit: 8}}
	l := AddLimiter("tag", &conf.LimitConfig{}, users, map[int]int{})
	taguuid := format.UserTag("tag", "u1")
	b1, reject := l.CheckLimit(taguuid, "1.2.3.4", true, false)
	if reject || b1 == nil {
		t.Fatalf("b1=%v reject=%v", b1, reject)
	}
	v, _ := l.UserLimitInfo.Load(taguuid)
	v.(*UserLimitInfo).mu.Lock()
	v.(*UserLimitInfo).DynamicSpeedLimit = 1
	v.(*UserLimitInfo).ExpireTime = time.Now().Add(time.Hour).Unix()
	v.(*UserLimitInfo).mu.Unlock()
	b2, _ := l.CheckLimit(taguuid, "1.2.3.4", true, false)
	if b2 == b1 {
		t.Fatal("bucket not replaced after rate change")
	}
	if int64(b2.Rate()) != 1000000/8 {
		t.Fatalf("rate=%v, want %v", b2.Rate(), 1000000/8)
	}
}

func TestDetermineSpeedLimitNegative(t *testing.T) {
	if got := determineSpeedLimit(-5, 10); got != 10 {
		t.Fatalf("got %d, want 10", got)
	}
	if got := determineSpeedLimit(-5, -1); got != 0 {
		t.Fatalf("got %d, want 0", got)
	}
}

// UDP sessions count toward device limit and online stats when
// countOnline is true (sing packet / xray SS UDP previously bypassed).
func TestCheckLimitUDPCountsDevice(t *testing.T) {
	Init()
	users := []panel.UserInfo{{Id: 1, Uuid: "u1", DeviceLimit: 1}}
	l := AddLimiter("tag", &conf.LimitConfig{}, users, map[int]int{})
	taguuid := format.UserTag("tag", "u1")
	if _, reject := l.CheckLimit(taguuid, "1.1.1.1", false, true); reject {
		t.Fatal("first UDP device rejected")
	}
	if _, reject := l.CheckLimit(taguuid, "2.2.2.2", false, true); !reject {
		t.Fatal("second UDP device accepted over limit")
	}
	if _, reject := l.CheckLimit(taguuid, "1.1.1.1", false, true); reject {
		t.Fatal("same UDP device rejected")
	}
	online, err := l.GetOnlineDevice()
	if err != nil || len(*online) != 1 || (*online)[0].IP != "1.1.1.1" {
		t.Fatalf("online=%v err=%v", online, err)
	}
	// Empty IP must not count as a device.
	if _, reject := l.CheckLimit(taguuid, "", false, true); reject {
		t.Fatal("empty IP rejected")
	}
}

// UpdateDynamicSpeedLimit must preserve the user's static limit,
// device limit and UID (the removed AddDynamicSpeedLimit helper
// wiped all three), and reject unknown users.
func TestUpdateDynamicSpeedLimitPreservesUser(t *testing.T) {
	Init()
	users := []panel.UserInfo{{Id: 7, Uuid: "u1", SpeedLimit: 8, DeviceLimit: 2}}
	l := AddLimiter("tag", &conf.LimitConfig{}, users, map[int]int{})
	defer DeleteLimiter("tag")

	if err := l.UpdateDynamicSpeedLimit("tag", "nobody", 1, time.Now().Add(time.Hour)); err == nil {
		t.Fatal("unknown user accepted")
	}
	if err := l.UpdateDynamicSpeedLimit("tag", "u1", 1, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	v, _ := l.UserLimitInfo.Load(format.UserTag("tag", "u1"))
	info := v.(*UserLimitInfo)
	info.mu.Lock()
	uid, static, device, dynamic := info.UID, info.SpeedLimit, info.DeviceLimit, info.DynamicSpeedLimit
	info.mu.Unlock()
	if uid != 7 || static != 8 || device != 2 || dynamic != 1 {
		t.Fatalf("uid=%d static=%d device=%d dynamic=%d", uid, static, device, dynamic)
	}
	// Effective rate is the dynamic 1 Mbps, not the static 8.
	b, reject := l.CheckLimit(format.UserTag("tag", "u1"), "1.2.3.4", true, false)
	if reject || b == nil || int64(b.Rate()) != 1000000/8 {
		t.Fatalf("bucket=%v reject=%v", b, reject)
	}
	// Negative limit clamps to 0 (no dynamic limit), static applies.
	if err := l.UpdateDynamicSpeedLimit("tag", "u1", -3, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	b, _ = l.CheckLimit(format.UserTag("tag", "u1"), "1.2.3.4", true, false)
	if b == nil || int64(b.Rate()) != 8*1000000/8 {
		t.Fatalf("after negative dynamic limit bucket=%v", b)
	}
}
