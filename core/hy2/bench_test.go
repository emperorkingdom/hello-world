package hy2

import (
	"fmt"
	"testing"

	"github.com/apernet/hysteria/core/v2/server"
	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/conf"
	"github.com/emperorkingdom/hello-world/limiter"
	"go.uber.org/zap"
)

// fakeStream only needs identity (map key) and Close; the embedded
// nil interface satisfies the rest of HyStream.
type fakeStream struct {
	server.HyStream
	id int
}

func (s *fakeStream) Close() error { return nil }

// UntraceStream with many users online: it used to scan every
// user's stream set under lock.
func BenchmarkUntraceStreamManyUsers(b *testing.B) {
	h := &HookServer{logger: zap.NewNop()}
	const users = 1000
	streams := make([]*fakeStream, users)
	for i := 0; i < users; i++ {
		streams[i] = &fakeStream{id: i}
		h.TraceStream(streams[i], &server.StreamStats{AuthID: fmt.Sprintf("uuid-%d", i)})
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s := streams[i%users]
		h.UntraceStream(s)
		h.TraceStream(s, &server.StreamStats{AuthID: fmt.Sprintf("uuid-%d", i%users)})
	}
}

func BenchmarkLogTraffic(b *testing.B) {
	limiter.Init()
	users := make([]panel.UserInfo, 2750)
	for i := range users {
		users[i] = panel.UserInfo{Id: i + 1, Uuid: fmt.Sprintf("uuid-%d", i)}
	}
	limiter.AddLimiter("bench-hy2", &conf.LimitConfig{}, users, map[int]int{})
	h := &HookServer{Tag: "bench-hy2", logger: zap.NewNop()}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !h.LogTraffic("uuid-100", 16384, 16384) {
			b.Fatal("rejected")
		}
	}
}

// Stream trace/untrace and user-kick cycles must not retain entries.
func TestStreamChurnNoLeak(t *testing.T) {
	h := &HookServer{logger: zap.NewNop()}
	for round := 0; round < 100; round++ {
		streams := make([]*fakeStream, 200)
		for i := range streams {
			streams[i] = &fakeStream{id: i}
			h.TraceStream(streams[i], &server.StreamStats{AuthID: fmt.Sprintf("uuid-%d", i%20)})
		}
		for i := 0; i < 100; i++ {
			h.UntraceStream(streams[i])
		}
		uuids := make([]string, 20)
		for i := range uuids {
			uuids[i] = fmt.Sprintf("uuid-%d", i)
		}
		h.closeUserStreams(uuids)
		if len(h.streams) != 0 || len(h.streamOwner) != 0 {
			t.Fatalf("round %d: streams=%d owner=%d retained", round, len(h.streams), len(h.streamOwner))
		}
	}
}
