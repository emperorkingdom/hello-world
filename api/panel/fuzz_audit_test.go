package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/emperorkingdom/hello-world/conf"
)

// FuzzAuditRouteParsing serves arbitrary node-config JSON and checks
// the audit-route / DNS extraction in GetNodeInfo stays bounded: a
// compact body (e.g. one route whose match string is "a,a,a,...")
// must not expand into millions of rule strings before the limiter
// caps ever see them.
func FuzzAuditRouteParsing(f *testing.F) {
	seeds := []string{
		`{"server_port":443,"routes":[{"match":"regexp:.*\\.ads\\..*,protocol:bittorrent","action":"block"}]}`,
		`{"server_port":443,"routes":[{"match":["regexp:a","protocol:tls",123,null],"action":"block"}]}`,
		`{"server_port":443,"routes":[{"match":"` + strings.Repeat("a,", 20000) + `a","action":"block"}]}`,
		`{"server_port":443,"routes":[{"match":"` + strings.Repeat("protocol:x,", 20000) + `protocol:y","action":"block"}]}`,
		`{"server_port":443,"routes":[{"match":"example.com,` + strings.Repeat("b,", 20000) + `c","action":"dns","action_value":"8.8.8.8"}]}`,
		`{"server_port":443,"routes":[{"match":["main","` + strings.Repeat("x", 2<<20) + `"],"action":"dns"}]}`,
		`{"server_port":443,"routes":[{"match":"main","action":"dns"}]}`,
		`{"server_port":443,"routes":[{"match":"","action":"block"},{"match":",,,","action":"block"}]}`,
		`{"server_port":443,"routes":[{"match":{"a":1},"action":"block"},{"match":true,"action":"dns"}]}`,
		`{"server_port":443,"routes":[` + strings.Repeat(`{"match":"a","action":"block"},`, 20000) + `{"match":"b","action":"block"}]}`,
	}
	for _, s := range seeds {
		f.Add([]byte(s), uint8(1))
		f.Add([]byte(s), uint8(7)) // hysteria2
	}
	f.Fuzz(func(t *testing.T, data []byte, typeIdx uint8) {
		if len(data) > 4<<20 {
			t.Skip()
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(data)
		}))
		defer srv.Close()
		c, err := New(&conf.ApiConfig{
			APIHost:  srv.URL,
			Key:      "token",
			NodeType: fuzzNodeTypes[int(typeIdx)%len(fuzzNodeTypes)],
			NodeID:   1,
		})
		if err != nil {
			t.Fatal(err)
		}
		node, err := c.GetNodeInfo()
		if err != nil || node == nil {
			return
		}
		if len(node.Rules.Regexp) > maxAuditRules || len(node.Rules.Protocol) > maxAuditRules {
			t.Fatalf("audit rules unbounded: %d regexp, %d protocol",
				len(node.Rules.Regexp), len(node.Rules.Protocol))
		}
		totalDomains := 0
		for _, v := range node.RawDNS.DNSMap {
			if domains, ok := v["domains"].([]string); ok {
				totalDomains += len(domains)
			}
		}
		if totalDomains > maxDNSDomains {
			t.Fatalf("dns domains unbounded: %d", totalDomains)
		}
		if len(node.RawDNS.DNSJson) > maxDNSJsonBytes {
			t.Fatalf("dns json unbounded: %d bytes", len(node.RawDNS.DNSJson))
		}
		if node.AnyTls != nil && len(node.AnyTls.PaddingScheme) > maxPaddingScheme {
			t.Fatalf("padding scheme unbounded: %d", len(node.AnyTls.PaddingScheme))
		}
	})
}

// FuzzNodeProtocolSettings unmarshals arbitrary JSON into every
// protocol's settings struct (the panel's per-protocol config) and
// runs the scalar conversions applied to them. No panics; bandwidth
// and interval values that survive must be in sane ranges after
// normalization.
func FuzzNodeProtocolSettings(f *testing.F) {
	seeds := []string{
		`{"server_port":443,"tls":2,"network":"ws","network_settings":{"path":"/x?ed=2048"},"tls_settings":{"server_name":"a","dest":"b:443","server_port":"443","short_id":"ab","private_key":"k","xver":"1"},"flow":"xtls-rprx-vision"}`,
		`{"server_port":443,"cipher":"2022-blake3-aes-256-gcm","server_key":"aGVsbG8="}`,
		`{"server_port":443,"network":"grpc","networkSettings":{"serviceName":"svc"}}`,
		`{"server_port":443,"congestion_control":"bbr","zero_rtt_handshake":true}`,
		`{"server_port":443,"padding_scheme":["stop=8","0=30-30"]}`,
		`{"server_port":443,"up_mbps":-100,"down_mbps":9223372036854775807,"obfs":"x"}`,
		`{"server_port":443,"up_mbps":100,"down_mbps":100,"obfs":"salamander","obfs-password":"p","ignore_client_bandwidth":true}`,
		`{"server_port":1e9,"base_config":{"push_interval":"1e300","pull_interval":-1}}`,
		`{"encryption":"mlkem768x25519plus.native.0rtt","encryption_settings":{"mode":"native","ticket":"t","server_padding":"100-111-1111","private_key":"k"}}`,
		`null`,
		`[]`,
		strings.Repeat("[", 10000),
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			t.Skip()
		}
		var v VAllssNode
		_ = json.Unmarshal(data, &v)
		var ss ShadowsocksNode
		_ = json.Unmarshal(data, &ss)
		var tr TrojanNode
		_ = json.Unmarshal(data, &tr)
		var tu TuicNode
		_ = json.Unmarshal(data, &tu)
		var at AnyTlsNode
		_ = json.Unmarshal(data, &at)
		var hy HysteriaNode
		_ = json.Unmarshal(data, &hy)
		var hy2 Hysteria2Node
		_ = json.Unmarshal(data, &hy2)
		var cm CommonNode
		if json.Unmarshal(data, &cm) == nil && cm.BaseConfig != nil {
			for _, iv := range []any{cm.BaseConfig.PushInterval, cm.BaseConfig.PullInterval} {
				d := NormalizePanelInterval(intervalToTime(iv))
				if d < MinPanelInterval || d > MaxPanelInterval {
					t.Fatalf("interval %v not clamped: %v", iv, d)
				}
			}
		}
		// Bandwidth normalization used before handing values to
		// cores (uint64 Mbps*Megabyte must not overflow).
		for _, mbps := range []int{hy.UpMbps, hy.DownMbps, hy2.UpMbps, hy2.DownMbps} {
			if got := ClampMbps(mbps); got < 0 || got > MaxMbps {
				t.Fatalf("ClampMbps(%d)=%d out of range", mbps, got)
			}
		}
	})
}
