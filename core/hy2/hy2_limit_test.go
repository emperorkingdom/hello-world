package hy2

import (
	"net"
	"testing"

	"github.com/apernet/hysteria/core/v2/server"
	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/conf"
	"github.com/emperorkingdom/hello-world/limiter"
)

func udpAddr(ip string) net.Addr {
	return &net.UDPAddr{IP: net.ParseIP(ip), Port: 12345}
}

// Device limit is enforced at Authenticate with exact identity, and
// one user's limit never rejects another user (old OverLimit flag
// could kill a legitimate connection of the same user).
func TestAuthenticateDeviceLimit(t *testing.T) {
	limiter.Init()
	users := []panel.UserInfo{
		{Id: 1, Uuid: "u1", DeviceLimit: 1},
		{Id: 2, Uuid: "u2"},
	}
	limiter.AddLimiter("tag", &conf.LimitConfig{}, users, map[int]int{})
	auth := &V2bX{Tag: "tag", usersMap: map[string]authUser{"u1": {uid: 1}, "u2": {uid: 2}}}

	if ok, _ := auth.Authenticate(udpAddr("1.1.1.1"), "u1", 0); !ok {
		t.Fatal("u1 first device rejected")
	}
	if ok, _ := auth.Authenticate(udpAddr("2.2.2.2"), "u1", 0); ok {
		t.Fatal("u1 second device accepted over limit")
	}
	if ok, _ := auth.Authenticate(udpAddr("1.1.1.1"), "u1", 0); !ok {
		t.Fatal("u1 same device re-auth rejected")
	}
	if ok, _ := auth.Authenticate(udpAddr("2.2.2.2"), "u2", 0); !ok {
		t.Fatal("u2 rejected by u1's limit (cross-user kill)")
	}
	if ok, _ := auth.Authenticate(udpAddr("3.3.3.3"), "unknown", 0); ok {
		t.Fatal("unknown user accepted")
	}
}

type fakeOutbound struct{ tcpCalls, udpCalls int }

func (f *fakeOutbound) TCP(info *server.RequestInfo, reqAddr string) (net.Conn, error) {
	f.tcpCalls++
	return nil, nil
}
func (f *fakeOutbound) UDP(info *server.RequestInfo, reqAddr string) (server.UDPConn, error) {
	f.udpCalls++
	return nil, nil
}
func (f *fakeOutbound) CheckUDP(info *server.RequestInfo, reqAddr string) error { return nil }

func TestLimitOutboundDomainRule(t *testing.T) {
	limiter.Init()
	users := []panel.UserInfo{{Id: 1, Uuid: "u1"}}
	l := limiter.AddLimiter("tag2", &conf.LimitConfig{}, users, map[int]int{})
	if err := l.UpdateRule(&panel.Rules{Regexp: []string{`blocked\.example\.com`}}); err != nil {
		t.Fatal(err)
	}
	next := &fakeOutbound{}
	o := &limitOutbound{tag: "tag2", next: next}
	info := &server.RequestInfo{AuthID: "u1", ClientAddr: udpAddr("1.1.1.1")}

	if _, err := o.TCP(info, "blocked.example.com:443"); err == nil {
		t.Fatal("blocked domain allowed")
	}
	if next.tcpCalls != 0 {
		t.Fatal("blocked domain reached next outbound")
	}
	if _, err := o.TCP(info, "ok.example.com:443"); err != nil {
		t.Fatalf("allowed domain rejected: %v", err)
	}
	if _, err := o.UDP(info, "blocked.example.com:53"); err == nil {
		t.Fatal("blocked UDP domain allowed")
	}
	if err := o.CheckUDP(info, "blocked.example.com:53"); err == nil {
		t.Fatal("blocked CheckUDP domain allowed")
	}
}
