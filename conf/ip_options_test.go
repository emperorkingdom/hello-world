package conf

import (
	"encoding/json"
	"strings"
	"testing"
)

func unmarshalOptions(t *testing.T, body string) (*Options, error) {
	t.Helper()
	o := &Options{ListenIP: "0.0.0.0", SendIP: "0.0.0.0", CertConfig: NewCertConfig()}
	err := json.Unmarshal([]byte(body), o)
	return o, err
}

// A typo'd/hostname ListenIP must be a config error: xray turned it
// into a wildcard listen, silently exposing a node meant to be
// pinned to one interface.
func TestOptionsListenIPValidation(t *testing.T) {
	for body, want := range map[string]string{
		`{}`:                          "0.0.0.0",
		`{"ListenIP":""}`:             "0.0.0.0",
		`{"ListenIP":"::"}`:           "::",
		`{"ListenIP":"[::1]"}`:        "::1",
		`{"ListenIP":" 127.0.0.1 "}`:  "127.0.0.1",
		`{"ListenIP":"2001:0DB8::1"}`: "2001:db8::1",
	} {
		o, err := unmarshalOptions(t, body)
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if o.ListenIP != want {
			t.Fatalf("%s: ListenIP=%q, want %q", body, o.ListenIP, want)
		}
	}
	for _, body := range []string{
		`{"ListenIP":"localhost"}`,
		`{"ListenIP":"127.0.0.01"}`,
		`{"ListenIP":"999.1.1.1"}`,
		`{"ListenIP":"fe80::1%eth0"}`,
		`{"SendIP":"not-an-ip"}`,
		`{"SendIP":"fe80::1%eth0"}`,
	} {
		if _, err := unmarshalOptions(t, body); err == nil {
			t.Fatalf("%s: expected error", body)
		}
	}
}

// Unspecified SendIP (incl. the built-in default) normalizes to
// unset so xray DNS is not restricted to one address family; a
// specific IP and the xray keywords survive.
func TestOptionsSendIPNormalization(t *testing.T) {
	for body, want := range map[string]string{
		`{}`:                         "",
		`{"SendIP":"0.0.0.0"}`:       "",
		`{"SendIP":"::"}`:            "",
		`{"SendIP":"[::]"}`:          "",
		`{"SendIP":"1.2.3.4"}`:       "1.2.3.4",
		`{"SendIP":"[2001:db8::2]"}`: "2001:db8::2",
		`{"SendIP":"origin"}`:        "origin",
		`{"SendIP":"srcip"}`:         "srcip",
	} {
		o, err := unmarshalOptions(t, body)
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if o.SendIP != want {
			t.Fatalf("%s: SendIP=%q, want %q", body, o.SendIP, want)
		}
	}
}

// Flat per-core options must parse even when Core is omitted (the
// selector/single-core path calls EnsureCoreOptions), and a nested
// options object wins over flat fields.
func TestEnsureCoreOptions(t *testing.T) {
	o, err := unmarshalOptions(t, `{"EnableDNS":true,"EnableProxyProtocol":true}`)
	if err != nil {
		t.Fatal(err)
	}
	if o.XrayOptions != nil {
		t.Fatal("XrayOptions parsed before core chosen")
	}
	if err := o.EnsureCoreOptions("xray"); err != nil {
		t.Fatal(err)
	}
	if !o.XrayOptions.EnableDNS || !o.XrayOptions.EnableProxyProtocol {
		t.Fatalf("flat xray options ignored: %+v", o.XrayOptions)
	}
	if o.XrayOptions.DNSType != "AsIs" {
		t.Fatalf("default DNSType lost: %q", o.XrayOptions.DNSType)
	}
	// Idempotent.
	if err := o.EnsureCoreOptions("xray"); err != nil {
		t.Fatal(err)
	}

	o, err = unmarshalOptions(t, `{"Core":"xray","EnableDNS":false,"XrayOptions":{"EnableDNS":true,"DNSType":"UseIPv6"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if !o.XrayOptions.EnableDNS || o.XrayOptions.DNSType != "UseIPv6" {
		t.Fatalf("nested XrayOptions ignored: %+v", o.XrayOptions)
	}

	o, err = unmarshalOptions(t, `{"EnableTFO":true,"MultiplexConfig":{"Enable":true,"Brutal":{"Enable":true,"UpMbps":-5,"DownMbps":99999999}}}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.EnsureCoreOptions("sing"); err != nil {
		t.Fatal(err)
	}
	if !o.SingOptions.TCPFastOpen {
		t.Fatal("flat sing options ignored")
	}
	if got := o.SingOptions.Multiplex.Brutal; got.UpMbps != 0 || got.DownMbps != 1000000 {
		t.Fatalf("Brutal Mbps not clamped: %+v", got)
	}
	if !strings.Contains(o.ListenIP, ".") {
		t.Fatalf("unexpected ListenIP %q", o.ListenIP)
	}
}
