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
