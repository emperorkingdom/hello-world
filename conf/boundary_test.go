package conf

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTempConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

// Empty/typo'd Cores or Nodes used to start and idle serving
// nothing; LoadFromPath must reject them with a pointer at the key.
func TestLoadFromPathEmptyCoresNodes(t *testing.T) {
	for name, body := range map[string]string{
		"empty":        `{}`,
		"typo nodes":   `{"Cores":[{"Type":"sing"}],"Node":[{"NodeID":1}]}`,
		"typo cores":   `{"Core":[{"Type":"sing"}],"Nodes":[{"NodeID":1,"NodeType":"vless"}]}`,
		"empty lists":  `{"Cores":[],"Nodes":[]}`,
		"null lists":   `{"Cores":null,"Nodes":null}`,
		"unknown core": `{"Cores":[{"Type":"singg"}],"Nodes":[{"NodeID":1,"NodeType":"vless"}]}`,
	} {
		c := New()
		if err := c.LoadFromPath(writeTempConfig(t, body)); err == nil {
			t.Fatalf("%s: expected error, cores=%v nodes=%v", name, c.CoresConfig, c.NodeConfig)
		}
	}
}

func TestLoadFromPathOversized(t *testing.T) {
	body := `{"Cores":[{"Type":"sing"}],"Nodes":[{"NodeID":1,"NodeType":"vless","Name":"` +
		strings.Repeat("a", maxConfigBytes) + `"}]}`
	c := New()
	err := c.LoadFromPath(writeTempConfig(t, body))
	if err == nil || !(strings.Contains(err.Error(), "too large") ||
		strings.Contains(err.Error(), "exceeds")) {
		t.Fatalf("err=%v, want size-limit error", err)
	}
}

// A nested Include was silently ignored, leaving a half-empty node.
func TestNestedIncludeRejected(t *testing.T) {
	dir := t.TempDir()
	inner := filepath.Join(dir, "inner.json")
	outer := filepath.Join(dir, "outer.json")
	if err := os.WriteFile(inner, []byte(`{"Include":"whatever.json"}`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outer, []byte(`{"Include":`+quoteJSON(inner)+`}`), 0644); err != nil {
		t.Fatal(err)
	}
	var nc NodeConfig
	err := json.Unmarshal([]byte(`{"Include":`+quoteJSON(outer)+`}`), &nc)
	if err == nil || !strings.Contains(err.Error(), "nested Include") {
		t.Fatalf("err=%v, want nested Include error", err)
	}
	// One level still works.
	leaf := filepath.Join(dir, "leaf.json")
	if err := os.WriteFile(leaf, []byte(`{"NodeID":9,"NodeType":"vless","ApiHost":"http://127.0.0.1"}`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"Include":`+quoteJSON(leaf)+`}`), &nc); err != nil {
		t.Fatal(err)
	}
	if nc.ApiConfig.NodeID != 9 {
		t.Fatalf("nodeID=%d", nc.ApiConfig.NodeID)
	}
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestOptionsLimitClamp(t *testing.T) {
	var o Options
	err := json.Unmarshal([]byte(`{"Core":"sing","LimitConfig":{
		"SpeedLimit":9223372036854775807,"DeviceLimit":-3,"ConnLimit":2000000,
		"DynamicSpeedLimitConfig":{"SpeedLimit":-1}}}`), &o)
	if err != nil {
		t.Fatal(err)
	}
	if o.LimitConfig.SpeedLimit != 1000000 {
		t.Fatalf("speed=%d", o.LimitConfig.SpeedLimit)
	}
	if o.LimitConfig.IPLimit != 0 || o.LimitConfig.ConnLimit != 1000000 {
		t.Fatalf("ip=%d conn=%d", o.LimitConfig.IPLimit, o.LimitConfig.ConnLimit)
	}
	if o.LimitConfig.DynamicSpeedLimitConfig.SpeedLimit != 0 {
		t.Fatalf("dynamic=%d", o.LimitConfig.DynamicSpeedLimitConfig.SpeedLimit)
	}
}

func TestCoreConfigUnknownType(t *testing.T) {
	var c CoreConfig
	if err := json.Unmarshal([]byte(`{"Type":"wireguard"}`), &c); err == nil {
		t.Fatal("expected error for unknown core Type")
	}
	if err := json.Unmarshal([]byte(`{"Type":" HYSTERIA2 ","Name":" hy "}`), &c); err != nil {
		t.Fatal(err)
	}
	if c.Type != "hysteria2" || c.Name != "hy" || c.Hysteria2Config == nil {
		t.Fatalf("type=%q name=%q cfg=%v", c.Type, c.Name, c.Hysteria2Config)
	}
}
