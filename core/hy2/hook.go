package hy2

import (
	"sync"
	"sync/atomic"

	"github.com/apernet/hysteria/core/v2/server"
	"github.com/emperorkingdom/hello-world/common/counter"
	"github.com/emperorkingdom/hello-world/common/format"
	"github.com/emperorkingdom/hello-world/limiter"

	"go.uber.org/zap"
)

var _ server.TrafficLogger = (*HookServer)(nil)

type HookServer struct {
	Tag                   string
	logger                *zap.Logger
	auth                  *V2bX
	Counter               sync.Map
	ReportMinTrafficBytes int64

	// streams tracks live TCP streams per auth id (uuid) so
	// DelUsers can interrupt them immediately. The hysteria
	// server API has no per-connection kick; closing the streams
	// plus LogTraffic returning false for a deleted user (which
	// makes the server close the whole QUIC connection) is the
	// closest equivalent.
	streamsMu sync.Mutex
	streams   map[string]map[server.HyStream]struct{}
	// streamOwner is the reverse index of streams: UntraceStream
	// used to scan every user's set under streamsMu (42us at 1000
	// users online, blocking all Trace/Untrace calls).
	streamOwner map[server.HyStream]string
	// trafficCounter caches Counter[h.Tag] so LogTraffic does not
	// allocate a throwaway TrafficCounter for LoadOrStore on every
	// chunk. The sync.Map stays for GetUserTrafficSlice/DelUsers.
	trafficCounter atomic.Pointer[counter.TrafficCounter]
	errLogThrottle logThrottle
}

func (h *HookServer) TraceStream(stream server.HyStream, stats *server.StreamStats) {
	if stats == nil {
		return
	}
	h.streamsMu.Lock()
	if h.streams == nil {
		h.streams = make(map[string]map[server.HyStream]struct{})
		h.streamOwner = make(map[server.HyStream]string)
	}
	set := h.streams[stats.AuthID]
	if set == nil {
		set = make(map[server.HyStream]struct{})
		h.streams[stats.AuthID] = set
	}
	set[stream] = struct{}{}
	h.streamOwner[stream] = stats.AuthID
	h.streamsMu.Unlock()
}

func (h *HookServer) UntraceStream(stream server.HyStream) {
	h.streamsMu.Lock()
	if id, ok := h.streamOwner[stream]; ok {
		delete(h.streamOwner, stream)
		if set := h.streams[id]; set != nil {
			delete(set, stream)
			if len(set) == 0 {
				delete(h.streams, id)
			}
		}
	}
	h.streamsMu.Unlock()
}

// closeUserStreams closes every live TCP stream of the given users.
// UDP sessions are not traced by the server; they end when the next
// datagram hits LogTraffic and it returns false for the deleted
// user, which closes the whole QUIC connection.
func (h *HookServer) closeUserStreams(uuids []string) {
	var toClose []server.HyStream
	h.streamsMu.Lock()
	for _, uuid := range uuids {
		for stream := range h.streams[uuid] {
			toClose = append(toClose, stream)
			delete(h.streamOwner, stream)
		}
		delete(h.streams, uuid)
	}
	h.streamsMu.Unlock()
	for _, stream := range toClose {
		_ = stream.Close()
	}
}

func (h *HookServer) LogTraffic(id string, tx, rx uint64) (ok bool) {
	// A deleted user must not keep transferring on an already
	// authenticated QUIC connection (auth is per-connection, not
	// per-stream), and must not recreate a traffic counter that
	// GetUserTrafficSlice would later drop as uid=0. Returning
	// false makes the hysteria server close the whole connection.
	var user authUser
	if h.auth != nil {
		user, ok = h.auth.lookup(id)
		if !ok {
			return false
		}
	} else {
		user.limitKey = format.UserTag(h.Tag, id)
	}

	limiterinfo, err := limiter.GetLimiter(h.Tag)
	if err != nil {
		// LogTraffic runs per chunk; a deleted node's surviving
		// QUIC connection would otherwise log at chunk rate.
		if h.errLogThrottle.allow() {
			h.logger.Error("Get limiter error", zap.String("tag", h.Tag), zap.Error(err))
		}
		return false
	}

	// Check the current rate even for an existing bucket: a long-lived
	// stream may outlive its dynamic limit. Do not count a device per chunk.
	bucket, reject := limiterinfo.CheckLimit(user.limitKey, "", false, false)
	if reject {
		return false
	}
	if bucket != nil {
		bucket.Wait(int64(tx + rx))
	}
	// Never hold the user lock while waiting. Serialize the final check and
	// counter write with deletion so a delayed chunk cannot recreate a
	// removed counter or charge a reassigned UUID.
	if h.auth != nil {
		h.auth.mutex.RLock()
		defer h.auth.mutex.RUnlock()
		if current, exists := h.auth.usersMap[id]; !exists || current.uid != user.uid {
			return false
		}
	}
	tc := h.trafficCounter.Load()
	if tc == nil {
		c, _ := h.Counter.LoadOrStore(h.Tag, counter.NewTrafficCounter())
		var ok bool
		tc, ok = c.(*counter.TrafficCounter)
		if !ok || tc == nil {
			return false
		}
		h.trafficCounter.Store(tc)
	}
	tc.AddUpDown(id, int64(tx), int64(rx))
	return true
}

func (s *HookServer) LogOnlineState(id string, online bool) {
}
