package sing

import (
	"context"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/emperorkingdom/hello-world/common/format"
	"github.com/emperorkingdom/hello-world/common/rate"

	"github.com/emperorkingdom/hello-world/limiter"
	"github.com/juju/ratelimit"

	"github.com/emperorkingdom/hello-world/common/counter"
	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-tun"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

var _ adapter.ConnectionTracker = (*HookServer)(nil)

type HookServer struct {
	counter sync.Map //map[string]*counter.TrafficCounter
	// logMu/logState throttle per-connection rejection logs: a
	// limited user (or a scanner hitting a deleted node) retrying
	// in a loop otherwise writes an Error line per attempt.
	logMu    sync.Mutex
	logState map[string]*rejectLogState
}

type rejectLogState struct {
	last       time.Time
	suppressed int
}

const rejectLogWindow = time.Minute

// logReject emits msg at most once per window per inbound+kind,
// appending how many repeats were suppressed. Level stays Error:
// the sing core's default log level is error, so Warn would make
// these rejections invisible by default.
func (h *HookServer) logReject(inbound, kind, msg string) {
	key := inbound + "|" + kind
	now := time.Now()
	h.logMu.Lock()
	if h.logState == nil {
		h.logState = make(map[string]*rejectLogState)
	}
	st, ok := h.logState[key]
	if ok && now.Sub(st.last) < rejectLogWindow {
		st.suppressed++
		h.logMu.Unlock()
		return
	}
	suppressed := 0
	if ok {
		suppressed = st.suppressed
		st.last = now
		st.suppressed = 0
	} else {
		h.logState[key] = &rejectLogState{last: now}
	}
	h.logMu.Unlock()
	if suppressed > 0 {
		msg = fmt.Sprintf("%s (suppressed %d repeats in last minute)", msg, suppressed)
	}
	log.Error(msg)
}

func (h *HookServer) ModeList() []string {
	return nil
}

// checkConn applies limiter + audit rules shared by TCP and UDP.
// It returns the rate bucket (may be nil) and whether to reject.
func (h *HookServer) checkConn(m adapter.InboundContext, isTCP bool, protocol string) (*ratelimit.Bucket, bool) {
	l, err := limiter.GetLimiter(m.Inbound)
	if err != nil {
		// No limiter means the node was deleted (or never registered);
		// reject instead of serving an uncounted, unlimited connection.
		h.logReject(m.Inbound, "no-limiter",
			fmt.Sprintf("get limiter for %s error: %s, reject connection", m.Inbound, err))
		return nil, true
	}
	taguuid := format.UserTag(m.Inbound, m.User)
	ip := m.Source.Addr.String()
	b, r := l.CheckLimit(taguuid, ip, isTCP, true)
	if r {
		h.logReject(m.Inbound, "limited",
			fmt.Sprintf("[%s] Limited %s by ip or conn", m.Inbound, m.User))
		return nil, true
	}
	destStr := destinationString(m.Destination)
	if l.CheckDomainRule(destStr) {
		h.logReject(m.Inbound, "domain-rule",
			fmt.Sprintf("User %s access domain %s reject by rule", m.User, destStr))
		return nil, true
	}
	if len(protocol) != 0 && l.CheckProtocolRule(protocol) {
		h.logReject(m.Inbound, "protocol-rule",
			fmt.Sprintf("User %s access protocol %s reject by rule", m.User, protocol))
		return nil, true
	}
	return b, false
}

func (h *HookServer) RoutedConnection(_ context.Context, conn net.Conn, m adapter.InboundContext, _ adapter.Rule, _ adapter.Outbound) net.Conn {
	bucket, reject := h.checkConn(m, true, m.Protocol)
	if reject {
		conn.Close()
		return conn
	}
	if bucket != nil {
		conn = rate.NewConnRateLimiter(conn, bucket)
	}
	t := h.trafficCounterFor(m.Inbound)
	conn = counter.NewConnCounter(conn, t.GetCounter(m.User))
	return conn
}

func (h *HookServer) RoutedPacketConnection(_ context.Context, conn N.PacketConn, m adapter.InboundContext, _ adapter.Rule, _ adapter.Outbound) N.PacketConn {
	bucket, reject := h.checkConn(m, false, m.Destination.Network())
	if reject {
		conn.Close()
		return conn
	}
	if bucket != nil {
		conn = rate.NewPacketConnRateLimiter(conn, bucket)
	}
	t := h.trafficCounterFor(m.Inbound)
	conn = counter.NewPacketConnCounter(conn, t.GetCounter(m.User))
	return conn
}

func (h *HookServer) RoutedFlow(_ context.Context, _ adapter.InboundContext, _ adapter.Rule, _ adapter.Outbound) tun.FlowTracker {
	return nil
}

// destinationString returns the bare domain or IP without the port,
// matching the xray dispatcher's rule input. AddrString() appends
// ":port", which made anchored panel rules like `example\.com$`
// never match on the sing core.
func destinationString(d M.Socksaddr) string {
	if d.Fqdn != "" {
		return d.Fqdn
	}
	return d.Addr.String()
}

// trafficCounterFor returns the per-inbound counter, creating it on
// first use. Load first so the common path does not allocate a
// throwaway TrafficCounter for LoadOrStore per connection.
func (h *HookServer) trafficCounterFor(inbound string) *counter.TrafficCounter {
	if v, ok := h.counter.Load(inbound); ok {
		return v.(*counter.TrafficCounter)
	}
	actual, _ := h.counter.LoadOrStore(inbound, counter.NewTrafficCounter())
	return actual.(*counter.TrafficCounter)
}
