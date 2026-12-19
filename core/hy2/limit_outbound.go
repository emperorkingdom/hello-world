package hy2

import (
	"errors"
	"net"

	"github.com/apernet/hysteria/core/v2/server"
	"github.com/emperorkingdom/hello-world/common/format"
	"github.com/emperorkingdom/hello-world/limiter"
)

// limitOutbound enforces device limits and panel domain audit rules
// synchronously per request. It replaces the old OverLimit flag: the
// EventLogger cannot reject, so violations used to set a per-user
// flag consumed by the next LogTraffic chunk of ANY of that user's
// connections, killing a legitimate device's whole QUIC connection
// while the violating device kept running.
type limitOutbound struct {
	tag  string
	next server.Outbound
}

var errLimited = errors.New("limited")

func (o *limitOutbound) check(info *server.RequestInfo, reqAddr string, countOnline bool) error {
	if info == nil {
		return errLimited // fail closed on a malformed request
	}
	lim, err := limiter.GetLimiter(o.tag)
	if err != nil {
		return errLimited // fail closed, same as sing/xray hooks
	}
	if countOnline {
		ip := ""
		if info.ClientAddr != nil {
			ip = extractIPFromAddr(info.ClientAddr)
		}
		if _, reject := lim.CheckLimit(format.UserTag(o.tag, info.AuthID), ip, false, true); reject {
			return errLimited
		}
	}
	if lim.CheckDomainRule(hostOnly(reqAddr)) {
		return errLimited
	}
	return nil
}

func (o *limitOutbound) TCP(info *server.RequestInfo, reqAddr string) (net.Conn, error) {
	if err := o.check(info, reqAddr, true); err != nil {
		return nil, err
	}
	return o.next.TCP(info, reqAddr)
}

func (o *limitOutbound) UDP(info *server.RequestInfo, reqAddr string) (server.UDPConn, error) {
	if err := o.check(info, reqAddr, true); err != nil {
		return nil, err
	}
	return o.next.UDP(info, reqAddr)
}

// CheckUDP is called for new UDP targets within a session; only the
// domain rule is re-checked to avoid recounting devices per target.
func (o *limitOutbound) CheckUDP(info *server.RequestInfo, reqAddr string) error {
	if err := o.check(info, reqAddr, false); err != nil {
		return err
	}
	return o.next.CheckUDP(info, reqAddr)
}
