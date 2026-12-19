package sing

import (
	"context"
	"fmt"
	"net"
	"sync"

	"github.com/emperorkingdom/hello-world/common/format"
	"github.com/emperorkingdom/hello-world/common/rate"

	"github.com/emperorkingdom/hello-world/limiter"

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
}

func (h *HookServer) ModeList() []string {
	return nil
}

func (h *HookServer) RoutedConnection(_ context.Context, conn net.Conn, m adapter.InboundContext, _ adapter.Rule, _ adapter.Outbound) net.Conn {
	l, err := limiter.GetLimiter(m.Inbound)
	if err != nil {
		// No limiter means the node was deleted (or never registered);
		// reject instead of serving an uncounted, unlimited connection.
		log.Warn("get limiter for ", m.Inbound, " error: ", err, ", reject connection")
		conn.Close()
		return conn
	}
	taguuid := format.UserTag(m.Inbound, m.User)
	ip := m.Source.Addr.String()
	if b, r := l.CheckLimit(taguuid, ip, true, true); r {
		conn.Close()
		log.Error("[", m.Inbound, "] ", "Limited ", m.User, " by ip or conn")
		return conn
	} else if b != nil {
		conn = rate.NewConnRateLimiter(conn, b)
	}
	if l != nil {
		destStr := destinationString(m.Destination)
		protocol := m.Protocol
		if l.CheckDomainRule(destStr) {
			log.Error(fmt.Sprintf(
				"User %s access domain %s reject by rule",
				m.User,
				destStr))
			conn.Close()
			return conn
		}
		if len(protocol) != 0 {
			if l.CheckProtocolRule(protocol) {
				log.Error(fmt.Sprintf(
					"User %s access protocol %s reject by rule",
					m.User,
					protocol))
				conn.Close()
				return conn
			}
		}
	}
	t := h.trafficCounterFor(m.Inbound)
	conn = counter.NewConnCounter(conn, t.GetCounter(m.User))
	return conn
}

func (h *HookServer) RoutedPacketConnection(_ context.Context, conn N.PacketConn, m adapter.InboundContext, _ adapter.Rule, _ adapter.Outbound) N.PacketConn {
	l, err := limiter.GetLimiter(m.Inbound)
	if err != nil {
		// No limiter means the node was deleted (or never registered);
		// reject instead of serving an uncounted, unlimited connection.
		log.Warn("get limiter for ", m.Inbound, " error: ", err, ", reject connection")
		conn.Close()
		return conn
	}
	ip := m.Source.Addr.String()
	taguuid := format.UserTag(m.Inbound, m.User)
	if b, r := l.CheckLimit(taguuid, ip, false, true); r {
		conn.Close()
		log.Error("[", m.Inbound, "] ", "Limited ", m.User, " by ip or conn")
		return conn
	} else if b != nil {
		conn = rate.NewPacketConnRateLimiter(conn, b)
	}
	if l != nil {
		destStr := destinationString(m.Destination)
		protocol := m.Destination.Network()
		if l.CheckDomainRule(destStr) {
			log.Error(fmt.Sprintf(
				"User %s access domain %s reject by rule",
				m.User,
				destStr))
			conn.Close()
			return conn
		}
		if len(protocol) != 0 {
			if l.CheckProtocolRule(protocol) {
				log.Error(fmt.Sprintf(
					"User %s access protocol %s reject by rule",
					m.User,
					protocol))
				conn.Close()
				return conn
			}
		}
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
