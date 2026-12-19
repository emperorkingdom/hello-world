package limiter

import (
	"math"
	"testing"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/common/format"
	"github.com/emperorkingdom/hello-world/conf"
)

// An absurd node/user speed limit overflowed the Mbps->bytes
// multiplication into a negative rate, silently disabling the
// limit. It must clamp to the 1 Tbps cap instead.
func TestCheckLimitHugeSpeedLimitClamped(t *testing.T) {
	Init()
	users := []panel.UserInfo{{Id: 1, Uuid: "u1", SpeedLimit: math.MaxInt32}}
	l := AddLimiter("t", &conf.LimitConfig{SpeedLimit: math.MaxInt32}, users, map[int]int{})
	bucket, reject := l.CheckLimit(format.UserTag("t", "u1"), "1.2.3.4", true, true)
	if reject {
		t.Fatal("rejected")
	}
	if bucket == nil {
		t.Fatal("no bucket: huge limit overflowed to unlimited")
	}
	want := int64(panel.MaxMbps) * 1000000 / 8
	if int64(bucket.Rate()) != want {
		t.Fatalf("rate=%v, want %d", bucket.Rate(), want)
	}
}
