package hy2

import (
	"encoding/binary"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/apernet/hysteria/extras/v2/outbounds"
	"github.com/emperorkingdom/hello-world/api/panel"
	"go.uber.org/zap"
)

// fakeDNSServer is a minimal DNS-over-TCP server answering A queries
// with a fixed IP (or no answer when answerIP is nil) and recording
// the queried names. Hand-rolled to avoid a test-only DNS dependency.
// TCP because the sandbox blocks UDP replies from listening sockets;
// the UDP resolver form is exercised on a real server instead.
type fakeDNSServer struct {
	ln       net.Listener
	answerIP net.IP
	mu       sync.Mutex
	queries  []string
}

func startFakeDNS(t *testing.T, answerIP string) *fakeDNSServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeDNSServer{ln: ln}
	if answerIP != "" {
		s.answerIP = net.ParseIP(answerIP).To4()
	}
	go s.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return s
}

func (s *fakeDNSServer) addr() string { return "tcp://" + s.ln.Addr().String() }

func (s *fakeDNSServer) queried(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, q := range s.queries {
		if q == name {
			return true
		}
	}
	return false
}

func (s *fakeDNSServer) serve() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handleConn(conn)
	}
}

func (s *fakeDNSServer) handleConn(conn net.Conn) {
	defer conn.Close()
	var lenBuf [2]byte
	if _, err := readFull(conn, lenBuf[:]); err != nil {
		return
	}
	req := make([]byte, binary.BigEndian.Uint16(lenBuf[:]))
	if _, err := readFull(conn, req); err != nil {
		return
	}
	resp := s.buildResponse(req)
	if resp == nil {
		return
	}
	var out [2]byte
	binary.BigEndian.PutUint16(out[:], uint16(len(resp)))
	_, _ = conn.Write(append(out[:], resp...))
}

func readFull(conn net.Conn, buf []byte) (int, error) {
	n := 0
	for n < len(buf) {
		m, err := conn.Read(buf[n:])
		n += m
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

func (s *fakeDNSServer) buildResponse(req []byte) []byte {
	if len(req) < 12 {
		return nil
	}
	// Parse QNAME.
	var labels []string
	off := 12
	for off < len(req) && req[off] != 0 {
		l := int(req[off])
		if off+1+l > len(req) {
			return nil
		}
		labels = append(labels, string(req[off+1:off+1+l]))
		off += 1 + l
	}
	if off+5 > len(req) {
		return nil
	}
	qtype := binary.BigEndian.Uint16(req[off+1 : off+3])
	questionEnd := off + 5
	name := strings.ToLower(strings.Join(labels, "."))
	s.mu.Lock()
	s.queries = append(s.queries, name)
	s.mu.Unlock()

	resp := make([]byte, 0, 512)
	resp = append(resp, req[0], req[1]) // ID
	resp = append(resp, 0x81, 0x80)     // QR, RD, RA, no error
	resp = append(resp, 0, 1)           // QDCOUNT
	ancount := uint16(0)
	if s.answerIP != nil && qtype == 1 { // A only; AAAA gets no answer
		ancount = 1
	}
	resp = append(resp, byte(ancount>>8), byte(ancount))
	resp = append(resp, 0, 0, 0, 0) // NSCOUNT, ARCOUNT
	resp = append(resp, req[12:questionEnd]...)
	if ancount == 1 {
		resp = append(resp, 0xc0, 0x0c)  // name pointer
		resp = append(resp, 0, 1, 0, 1)  // type A, class IN
		resp = append(resp, 0, 0, 0, 60) // TTL
		resp = append(resp, 0, 4)        // RDLENGTH
		resp = append(resp, []byte(s.answerIP)...)
	}
	return resp
}

// recordOutbound is a PluggableOutbound stub capturing what reached it.
type recordOutbound struct {
	mu       sync.Mutex
	tcpHosts []string
	udpHosts []string
	lastInfo *outbounds.ResolveInfo
}

func (r *recordOutbound) record(host string, info *outbounds.ResolveInfo, udp bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if udp {
		r.udpHosts = append(r.udpHosts, host)
	} else {
		r.tcpHosts = append(r.tcpHosts, host)
	}
	if info != nil {
		cp := *info
		r.lastInfo = &cp
	} else {
		r.lastInfo = nil
	}
}

func (r *recordOutbound) TCP(reqAddr *outbounds.AddrEx) (net.Conn, error) {
	r.record(reqAddr.Host, reqAddr.ResolveInfo, false)
	c1, _ := net.Pipe()
	return c1, nil
}

func (r *recordOutbound) UDP(reqAddr *outbounds.AddrEx) (outbounds.UDPConn, error) {
	r.record(reqAddr.Host, reqAddr.ResolveInfo, true)
	return &stubUDPConn{}, nil
}

func (r *recordOutbound) CheckUDP(reqAddr *outbounds.AddrEx) error {
	r.record(reqAddr.Host, reqAddr.ResolveInfo, true)
	return nil
}

type stubUDPConn struct{}

func (s *stubUDPConn) ReadFrom(b []byte) (int, *outbounds.AddrEx, error) {
	return 0, nil, net.ErrClosed
}
func (s *stubUDPConn) WriteTo(b []byte, addr *outbounds.AddrEx) (int, error) {
	return len(b), nil
}
func (s *stubUDPConn) Close() error { return nil }

func TestDomainMatcherSemantics(t *testing.T) {
	cases := []struct {
		rule, host string
		want       bool
	}{
		{"domain:example.com", "example.com", true},
		{"domain:example.com", "www.example.com", true},
		{"domain:example.com", "notexample.com", false},
		{"domain:example.com", "example.com.evil.com", false},
		{"full:www.example.com", "www.example.com", true},
		{"full:www.example.com", "example.com", false},
		{"keyword:ample", "example.com", true},
		{"example.com", "www.example.com", true}, // plain = keyword (xray)
		{"regexp:^www\\..*\\.com$", "www.example.com", true},
		{"regexp:^www\\.", "api.example.com", false},
		{"domain:EXAMPLE.com", "WWW.EXAMPLE.COM", true}, // rule lower-cased, host normalized by dispatch
	}
	for _, c := range cases {
		m, err := compileDomainMatcher(c.rule, false)
		if err != nil {
			t.Fatalf("%s: %v", c.rule, err)
		}
		host := strings.TrimSuffix(strings.ToLower(c.host), ".")
		if got := m.match(host); got != c.want {
			t.Errorf("rule %q host %q: got %v want %v", c.rule, c.host, got, c.want)
		}
	}
	for _, bad := range []string{"geosite:cn", "ext:file.dat:cn", "regexp:[", "domain:", ""} {
		if _, err := compileDomainMatcher(bad, false); err == nil {
			t.Errorf("rule %q: expected error", bad)
		}
	}
}

func TestPanelDNSMapDispatch(t *testing.T) {
	fake := startFakeDNS(t, "203.0.113.7")
	base := &recordOutbound{}
	fallback := &recordOutbound{}
	raw := panel.RawDNS{DNSMap: map[string]map[string]interface{}{
		"0": {"address": fake.addr(), "domains": []string{"domain:example.com"}},
	}}
	ob := wrapPanelDNS(raw, base, fallback, zap.NewNop())
	if ob == outbounds.PluggableOutbound(fallback) {
		t.Fatal("panel DNS not applied")
	}

	// Matched domain resolves via the panel DNS server.
	conn, err := ob.TCP(&outbounds.AddrEx{Host: "www.example.com", Port: 443})
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if !fake.queried("www.example.com") {
		t.Fatal("panel DNS server was not queried for matched domain")
	}
	if base.lastInfo == nil || base.lastInfo.IPv4 == nil ||
		base.lastInfo.IPv4.String() != "203.0.113.7" {
		t.Fatalf("base outbound got ResolveInfo %+v, want 203.0.113.7", base.lastInfo)
	}
	if len(fallback.tcpHosts) != 0 {
		t.Fatalf("matched domain leaked to fallback: %v", fallback.tcpHosts)
	}

	// Unmatched domain goes down the old chain, no panel query.
	conn, err = ob.TCP(&outbounds.AddrEx{Host: "other.org", Port: 443})
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if fake.queried("other.org") {
		t.Fatal("unmatched domain queried panel DNS")
	}
	if len(fallback.tcpHosts) != 1 || fallback.tcpHosts[0] != "other.org" {
		t.Fatalf("unmatched domain did not reach fallback: %v", fallback.tcpHosts)
	}

	// IP targets never match.
	conn, err = ob.TCP(&outbounds.AddrEx{Host: "198.51.100.9", Port: 443})
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if len(fallback.tcpHosts) != 2 {
		t.Fatalf("IP target did not reach fallback: %v", fallback.tcpHosts)
	}

	// UDP + CheckUDP dispatch the same way.
	if err := ob.CheckUDP(&outbounds.AddrEx{Host: "api.example.com", Port: 53}); err != nil {
		t.Fatal(err)
	}
	if base.lastInfo == nil || base.lastInfo.IPv4 == nil ||
		base.lastInfo.IPv4.String() != "203.0.113.7" {
		t.Fatalf("CheckUDP ResolveInfo %+v, want 203.0.113.7", base.lastInfo)
	}
	udpConn, err := ob.UDP(&outbounds.AddrEx{Host: "example.com", Port: 53})
	if err != nil {
		t.Fatal(err)
	}
	_ = udpConn.Close()
	if !fake.queried("example.com") {
		t.Fatal("UDP matched domain did not query panel DNS")
	}
}

func TestPanelDNSFailureFallsBack(t *testing.T) {
	// Server that answers with no records: resolver yields no IP,
	// gate must replay down the fallback chain instead of failing.
	fake := startFakeDNS(t, "")
	base := &recordOutbound{}
	fallback := &recordOutbound{}
	raw := panel.RawDNS{DNSMap: map[string]map[string]interface{}{
		"0": {"address": fake.addr(), "domains": []string{"domain:example.com"}},
	}}
	ob := wrapPanelDNS(raw, base, fallback, zap.NewNop())
	start := time.Now()
	conn, err := ob.TCP(&outbounds.AddrEx{Host: "www.example.com", Port: 443})
	if err != nil {
		t.Fatalf("fallback failed: %v", err)
	}
	_ = conn.Close()
	if time.Since(start) > 5*time.Second {
		t.Fatalf("fallback took too long: %v", time.Since(start))
	}
	if len(base.tcpHosts) != 0 {
		t.Fatalf("unresolved request reached base: %v", base.tcpHosts)
	}
	if len(fallback.tcpHosts) != 1 || fallback.lastInfo != nil {
		t.Fatalf("fallback got hosts=%v info=%+v, want clean replay",
			fallback.tcpHosts, fallback.lastInfo)
	}
}

func TestPanelDNSJsonDefaultAndHosts(t *testing.T) {
	matched := startFakeDNS(t, "203.0.113.7")
	def := startFakeDNS(t, "203.0.113.8")
	base := &recordOutbound{}
	fallback := &recordOutbound{}
	raw := panel.RawDNS{DNSJson: []byte(`{
		"servers": [
			{"address": "` + matched.addr() + `", "domains": ["domain:example.com"]},
			"` + def.addr() + `"
		],
		"hosts": {"pinned.example.org": "203.0.113.9"}
	}`)}
	ob := wrapPanelDNS(raw, base, fallback, zap.NewNop())

	conn, err := ob.TCP(&outbounds.AddrEx{Host: "www.example.com", Port: 443})
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if base.lastInfo == nil || base.lastInfo.IPv4.String() != "203.0.113.7" {
		t.Fatalf("matched via JSON: %+v", base.lastInfo)
	}

	// Unmatched uses the JSON default server, not the old chain.
	conn, err = ob.TCP(&outbounds.AddrEx{Host: "other.org", Port: 443})
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if !def.queried("other.org") {
		t.Fatal("default JSON server not queried for unmatched domain")
	}
	if base.lastInfo == nil || base.lastInfo.IPv4.String() != "203.0.113.8" {
		t.Fatalf("unmatched via default: %+v", base.lastInfo)
	}
	if len(fallback.tcpHosts) != 0 {
		t.Fatalf("old chain used despite JSON default: %v", fallback.tcpHosts)
	}

	// Hosts pin wins without any DNS query.
	conn, err = ob.TCP(&outbounds.AddrEx{Host: "pinned.example.org", Port: 443})
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if base.lastInfo == nil || base.lastInfo.IPv4.String() != "203.0.113.9" {
		t.Fatalf("hosts pin: %+v", base.lastInfo)
	}
	if matched.queried("pinned.example.org") || def.queried("pinned.example.org") {
		t.Fatal("hosts-pinned domain was queried")
	}
}

func TestPanelDNSNoopAndDegrade(t *testing.T) {
	base := &recordOutbound{}
	fallback := &recordOutbound{}

	// No panel DNS: identical chain object back (production state).
	if ob := wrapPanelDNS(panel.RawDNS{}, base, fallback, zap.NewNop()); ob != outbounds.PluggableOutbound(fallback) {
		t.Fatal("empty panel DNS changed the chain")
	}

	// All-unusable panel DNS degrades to the old chain, never errors.
	raw := panel.RawDNS{DNSMap: map[string]map[string]interface{}{
		"0": {"address": "fakedns", "domains": []string{"geosite:cn"}},
		"1": {"address": "", "domains": []string{"domain:example.com"}},
	}}
	if ob := wrapPanelDNS(raw, base, fallback, zap.NewNop()); ob != outbounds.PluggableOutbound(fallback) {
		t.Fatal("unusable panel DNS changed the chain")
	}

	// Bad JSON degrades too.
	raw = panel.RawDNS{DNSJson: []byte("{not json")}
	if ob := wrapPanelDNS(raw, base, fallback, zap.NewNop()); ob != outbounds.PluggableOutbound(fallback) {
		t.Fatal("bad DNS JSON changed the chain")
	}
}

func TestPanelResolverFactoryForms(t *testing.T) {
	for _, addr := range []string{
		"1.1.1.1", "1.1.1.1:5353", "[2001:db8::1]", "localhost",
		"https://dns.google/dns-query", "https+local://1.1.1.1/dns-query",
		"tcp://1.1.1.1", "tcp+local://1.1.1.1:53", "tls://dns.google",
	} {
		if _, err := panelResolverFactory(addr, 0); err != nil {
			t.Errorf("address %q: %v", addr, err)
		}
	}
	for _, addr := range []string{"", "quic+local://1.1.1.1", "h2c://1.1.1.1"} {
		if _, err := panelResolverFactory(addr, 0); err == nil {
			t.Errorf("address %q: expected error", addr)
		}
	}
	// Separate xray port field.
	if got := withPort("1.1.1.1", 5353); got != "1.1.1.1:5353" {
		t.Errorf("withPort = %q", got)
	}
	if got := withPort("1.1.1.1:53", 5353); got != "1.1.1.1:53" {
		t.Errorf("withPort existing = %q", got)
	}
}
