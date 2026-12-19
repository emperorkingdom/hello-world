package xray

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/conf"
)

// A non-IP ListenIP must error instead of silently listening on
// all interfaces (xray ParseAddress domain fallback).
func TestBuildInboundRejectsNonIPListen(t *testing.T) {
	info := &panel.NodeInfo{
		Type:   "vless",
		VAllss: &panel.VAllssNode{},
		Common: &panel.CommonNode{ServerPort: 443},
	}
	info.VAllss.CommonNode = *info.Common
	for _, listen := range []string{"localhost", "127.0.0.01", "999.1.1.1"} {
		opts := &conf.Options{
			ListenIP:    listen,
			CertConfig:  &conf.CertConfig{CertMode: "none"},
			XrayOptions: conf.NewXrayOptions(),
		}
		if _, err := buildInbound(opts, info, "tag"); err == nil {
			t.Fatalf("ListenIP %q accepted", listen)
		}
	}
	for _, listen := range []string{"127.0.0.1", "::", "[::1]", ""} {
		opts := &conf.Options{
			ListenIP:    listen,
			CertConfig:  &conf.CertConfig{CertMode: "none"},
			XrayOptions: conf.NewXrayOptions(),
		}
		if _, err := buildInbound(opts, info, "tag"); err != nil {
			t.Fatalf("ListenIP %q rejected: %v", listen, err)
		}
	}
}

func TestEffectiveSendIPAndDomainStrategy(t *testing.T) {
	for in, want := range map[string]string{
		"":            "",
		"0.0.0.0":     "",
		"::":          "",
		"[::]":        "",
		"1.2.3.4":     "1.2.3.4",
		"2001:db8::2": "2001:db8::2",
		"origin":      "origin",
	} {
		if got := effectiveSendIP(in); got != want {
			t.Fatalf("effectiveSendIP(%q)=%q, want %q", in, got, want)
		}
	}
	if got := effectiveDomainStrategy(nil); got != "Asis" {
		t.Fatalf("nil options strategy=%q", got)
	}
	o := conf.NewXrayOptions() // DNSType defaults to AsIs
	if got := effectiveDomainStrategy(o); got != "Asis" {
		t.Fatalf("EnableDNS off strategy=%q", got)
	}
	o.EnableDNS = true
	if got := effectiveDomainStrategy(o); got != "UseIP" {
		t.Fatalf("EnableDNS with default DNSType strategy=%q, want UseIP", got)
	}
	o.DNSType = "UseIPv6"
	if got := effectiveDomainStrategy(o); got != "UseIPv6" {
		t.Fatalf("explicit DNSType strategy=%q", got)
	}
}

func TestParseConnectionConfigClamp(t *testing.T) {
	p := parseConnectionConfig(&conf.XrayConnectionConfig{
		Handshake:    1 << 30,
		ConnIdle:     30,
		UplinkOnly:   2,
		DownlinkOnly: 4,
		BufferSize:   1 << 30,
	})
	if *p.Handshake != 86400 {
		t.Fatalf("Handshake=%d, want clamp 86400", *p.Handshake)
	}
	if *p.BufferSize != 4096 {
		t.Fatalf("BufferSize=%d, want clamp 4096", *p.BufferSize)
	}
	p = parseConnectionConfig(&conf.XrayConnectionConfig{BufferSize: -100})
	if *p.BufferSize != -1 {
		t.Fatalf("BufferSize=%d, want -1", *p.BufferSize)
	}
}

// saveDnsConfig writes atomically, leaves no temp files, and is a
// no-op when content is unchanged.
func TestSaveDnsConfigAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dns.json")
	dns := []byte(`{"servers":["1.1.1.1"],"tag":"dns_inbound"}`)
	if err := saveDnsConfig(dns, path); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(dns) {
		t.Fatalf("dns file=%q err=%v", got, err)
	}
	if err := saveDnsConfig(dns, path); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".v2bx-dns-") || strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
	// Read-only directory: error, and the old file survives.
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	if err := saveDnsConfig([]byte(`{"servers":["8.8.8.8"]}`), path); err == nil {
		t.Fatal("write to read-only dir succeeded")
	}
	got, _ = os.ReadFile(path)
	if string(got) != string(dns) {
		t.Fatalf("dns file clobbered on failed write: %q", got)
	}
}
