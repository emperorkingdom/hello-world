package hy2

import (
	"testing"
	"time"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/common/format"
	"github.com/emperorkingdom/hello-world/conf"
	"github.com/emperorkingdom/hello-world/core"
	"github.com/emperorkingdom/hello-world/limiter"
)

const chunkTag = "[http://panel.example.test:15000]-hysteria2:123"
const chunkUUID = "00000000-0000-4000-8000-000000000001"

func chunkFixture(t testing.TB) (*HookServer, *limiter.Limiter) {
	t.Helper()
	a := &V2bX{Tag: chunkTag, usersMap: make(map[string]authUser)}
	h := &HookServer{Tag: chunkTag, auth: a}
	s := &Hysteria2{Hy2nodes: map[string]*Hysteria2node{chunkTag: {Auth: a, TrafficLogger: h}}}
	users := []panel.UserInfo{{Id: 1, Uuid: chunkUUID}}
	l := limiter.AddLimiter(chunkTag, &conf.LimitConfig{}, users, nil)
	t.Cleanup(func() { limiter.DeleteLimiter(chunkTag) })
	if _, err := s.AddUsers(&core.AddUsersParams{Tag: chunkTag, Users: users}); err != nil {
		t.Fatal(err)
	}
	return h, l
}

func BenchmarkChunkLongTag(b *testing.B) {
	h, _ := chunkFixture(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !h.LogTraffic(chunkUUID, 16384, 16384) {
			b.Fatal("rejected")
		}
	}
}

func TestLongStreamExpiredBucket(t *testing.T) {
	h, l := chunkFixture(t)
	key := format.UserTag(chunkTag, chunkUUID)
	if err := l.UpdateDynamicSpeedLimit(chunkTag, chunkUUID, 10, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	bucket, reject := l.CheckLimit(key, "", false, false)
	if bucket == nil || reject {
		t.Fatal("missing bucket")
	}
	// Expire the same cached bucket without opening a new connection.
	if err := l.UpdateDynamicSpeedLimit(chunkTag, chunkUUID, 10, time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	l.SpeedLimiter.Store(key, bucket)
	if !h.LogTraffic(chunkUUID, 8, 0) {
		t.Fatal("unexpected denial")
	}
	if _, ok := l.SpeedLimiter.Load(key); ok {
		t.Fatal("expired dynamic bucket still active")
	}
}
