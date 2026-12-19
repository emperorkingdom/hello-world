package conf

import (
	"encoding/json"
	"testing"
)

func TestCoreConfigTypeCaseNormalized(t *testing.T) {
	var c CoreConfig
	if err := json.Unmarshal([]byte(`{"Type":"Sing"}`), &c); err != nil {
		t.Fatal(err)
	}
	if c.Type != "sing" || c.SingConfig == nil {
		t.Fatalf("type=%q singConfig=%v", c.Type, c.SingConfig)
	}
}

func TestOptionsCoreCaseAndUnknown(t *testing.T) {
	var o Options
	if err := json.Unmarshal([]byte(`{"Core":"XRAY","CertConfig":{"CertMode":"DNS"}}`), &o); err != nil {
		t.Fatal(err)
	}
	if o.Core != "xray" || o.XrayOptions == nil {
		t.Fatalf("core=%q xrayOptions=%v", o.Core, o.XrayOptions)
	}
	if o.CertConfig.CertMode != "dns" {
		t.Fatalf("certMode=%q", o.CertConfig.CertMode)
	}
	var bad Options
	if err := json.Unmarshal([]byte(`{"Core":"singg"}`), &bad); err == nil {
		t.Fatal("expected error for unknown Core")
	}
}

func TestCertConfigExpandPath(t *testing.T) {
	c := &CertConfig{CertDomain: "a.example.com", Email: "x@y.z",
		CertFile: "/etc/{domain}/cert.pem", KeyFile: "/etc/{email}.key"}
	if got := c.ExpandedCertFile(); got != "/etc/a.example.com/cert.pem" {
		t.Fatal(got)
	}
	if got := c.ExpandedKeyFile(); got != "/etc/x@y.z.key" {
		t.Fatal(got)
	}
}
