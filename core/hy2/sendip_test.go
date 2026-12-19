package hy2

import (
	"net"
	"testing"

	"github.com/emperorkingdom/hello-world/api/panel"
	"go.uber.org/zap"
)

func TestSendIPOutboundConfig(t *testing.T) {
	n := &Hysteria2node{Logger: zap.NewNop()}
	// Default outbound with a v4 SendIP builds fine.
	if _, err := n.getOutboundConfig(&serverConfig{}, panel.RawDNS{}, "127.0.0.1"); err != nil {
		t.Fatalf("default+SendIP: %v", err)
	}
	if _, err := n.getOutboundConfig(&serverConfig{}, panel.RawDNS{}, "::1"); err != nil {
		t.Fatalf("default+SendIPv6: %v", err)
	}
	// origin/srcip and garbage are rejected, not silently ignored.
	for _, bad := range []string{"origin", "srcip", "not-an-ip"} {
		if _, err := n.getOutboundConfig(&serverConfig{}, panel.RawDNS{}, bad); err == nil {
			t.Fatalf("SendIP %q accepted", bad)
		}
	}
	// socks5/http egress cannot be pinned.
	for _, typ := range []string{"socks5", "http"} {
		c := &serverConfig{Outbounds: []serverConfigOutboundEntry{{Name: "x", Type: typ}}}
		if _, err := n.getOutboundConfig(c, panel.RawDNS{}, "127.0.0.1"); err == nil {
			t.Fatalf("SendIP with %s outbound accepted", typ)
		}
	}
	// Explicit bind config conflicts with SendIP.
	if _, err := directOutboundWithSendIP(
		serverConfigOutboundDirect{BindIPv4: "127.0.0.2"}, net.ParseIP("127.0.0.1")); err == nil {
		t.Fatal("bindIPv4+SendIP conflict accepted")
	}
}

func TestSendIPModeConflictAndACLBuiltin(t *testing.T) {
	if _, err := directOutboundWithSendIP(
		serverConfigOutboundDirect{Mode: "6"}, net.ParseIP("127.0.0.1")); err == nil {
		t.Fatal("mode 6 + v4 SendIP accepted")
	}
	if _, err := directOutboundWithSendIP(
		serverConfigOutboundDirect{Mode: "auto"}, net.ParseIP("127.0.0.1")); err != nil {
		t.Fatalf("mode auto + v4 SendIP: %v", err)
	}
	// ACL with only a named direct entry: builtin "direct" must be
	// provided pinned (build must succeed; leak would be silent).
	n := &Hysteria2node{Logger: zap.NewNop()}
	c := &serverConfig{
		Outbounds: []serverConfigOutboundEntry{{Name: "main", Type: "direct"}},
	}
	c.ACL.Inline = []string{"direct(all)"}
	if _, err := n.getOutboundConfig(c, panel.RawDNS{}, "127.0.0.1"); err != nil {
		t.Fatalf("ACL+SendIP: %v", err)
	}
}
