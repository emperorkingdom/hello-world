package limiter

import (
	"testing"
	"time"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/common/format"
	"github.com/emperorkingdom/hello-world/conf"
)

// Dynamic-limit expiry follows the monotonic deadline, not the
// wall-clock Unix field: a clock step must not expire/extend it.
func TestDynamicLimitMonotonicDeadline(t *testing.T) {
	Init()
	users := []panel.UserInfo{{Id: 1, Uuid: "u1"}}
	l := AddLimiter("tag", &conf.LimitConfig{}, users, nil)
	taguuid := format.UserTag("tag", "u1")

	// Deadline already passed (monotonic), wall field in future.
	if err := l.UpdateDynamicSpeedLimit("tag", "u1", 10, time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	v, _ := l.UserLimitInfo.Load(taguuid)
	v.(*UserLimitInfo).ExpireTime = time.Now().Add(time.Hour).Unix()
	if l.SpeedLimitApplies(taguuid) {
		t.Fatal("expired dynamic limit still applies (wall clock consulted)")
	}
	if bucket, reject := l.CheckLimit(taguuid, "1.2.3.4", true, false); reject || bucket != nil {
		t.Fatalf("expired limit: bucket=%v reject=%v, want unlimited", bucket, reject)
	}

	// Deadline in future (monotonic), wall field in past.
	if err := l.UpdateDynamicSpeedLimit("tag", "u1", 10, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	v, _ = l.UserLimitInfo.Load(taguuid)
	v.(*UserLimitInfo).ExpireTime = time.Now().Add(-time.Hour).Unix()
	if !l.SpeedLimitApplies(taguuid) {
		t.Fatal("live dynamic limit dropped by wall-clock field")
	}
	if bucket, reject := l.CheckLimit(taguuid, "1.2.3.4", true, false); reject || bucket == nil {
		t.Fatalf("live limit: bucket=%v reject=%v, want bucket", bucket, reject)
	}
}
