package sing

import (
	"encoding/json"
	"testing"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/conf"
	"github.com/sagernet/sing-box/option"
)

// FuzzSingNodeOptions turns arbitrary panel protocol-settings JSON
// (all 8 node types) into sing inbound options. Must never panic,
// and numeric fields cast to narrower types downstream (port,
// early-data, reality xver, bandwidth) must not wrap silently.
func FuzzSingNodeOptions(f *testing.F) {
	seeds := []string{
		`{"server_port":443,"tls":2,"network":"tcp","tls_settings":{"server_name":"a","dest":"b:443","server_port":"443","short_id":"ab","private_key":"k","xver":"1"}}`,
		`{"server_port":443,"tls":1,"network":"ws","network_settings":{"path":"/x?ed=99999999999","headers":{"Host":"h"}}}`,
		`{"server_port":443,"network":"grpc","network_settings":{"serviceName":"svc"}}`,
		`{"server_port":443,"network":"httpupgrade","network_settings":{"path":"/p","host":"h"}}`,
		`{"server_port":443,"network":"tcp","network_settings":{"header":{"type":"http","request":{"version":"1.1","method":"GET","path":["/"],"headers":{"Host":["h"]}}}}}`,
		`{"server_port":443,"cipher":"2022-blake3-aes-128-gcm","server_key":"aGVsbG8="}`,
		`{"server_port":443,"network":"ws","networkSettings":{"path":"/x?ed=-5"}}`,
		`{"server_port":443,"congestion_control":"bbr","zero_rtt_handshake":true}`,
		`{"server_port":443,"padding_scheme":["stop=8"]}`,
		`{"server_port":443,"up_mbps":-1,"down_mbps":9223372036854775807,"obfs":"x"}`,
		`{"server_port":443,"up_mbps":100,"down_mbps":100,"obfs":"salamander","obfs-password":"p"}`,
		`{"server_port":70000}`,
	}
	types := []string{"vless", "vmess", "shadowsocks", "trojan", "tuic", "anytls", "hysteria", "hysteria2"}
	for _, s := range seeds {
		for i := range types {
			f.Add([]byte(s), uint8(i))
		}
	}
	f.Fuzz(func(t *testing.T, data []byte, typeIdx uint8) {
		if len(data) > 256<<10 {
			t.Skip()
		}
		typ := types[int(typeIdx)%len(types)]
		info := &panel.NodeInfo{Type: typ}
		var cm *panel.CommonNode
		switch typ {
		case "vmess", "vless":
			rsp := &panel.VAllssNode{}
			if json.Unmarshal(data, rsp) != nil {
				return
			}
			if len(rsp.NetworkSettingsBack) > 0 {
				rsp.NetworkSettings = rsp.NetworkSettingsBack
			}
			if rsp.TlsSettingsBack != nil {
				rsp.TlsSettings = *rsp.TlsSettingsBack
			}
			cm = &rsp.CommonNode
			info.VAllss = rsp
			info.Security = rsp.Tls
		case "shadowsocks":
			rsp := &panel.ShadowsocksNode{}
			if json.Unmarshal(data, rsp) != nil {
				return
			}
			cm, info.Shadowsocks = &rsp.CommonNode, rsp
		case "trojan":
			rsp := &panel.TrojanNode{}
			if json.Unmarshal(data, rsp) != nil {
				return
			}
			cm, info.Trojan, info.Security = &rsp.CommonNode, rsp, panel.Tls
		case "tuic":
			rsp := &panel.TuicNode{}
			if json.Unmarshal(data, rsp) != nil {
				return
			}
			cm, info.Tuic, info.Security = &rsp.CommonNode, rsp, panel.Tls
		case "anytls":
			rsp := &panel.AnyTlsNode{}
			if json.Unmarshal(data, rsp) != nil {
				return
			}
			cm, info.AnyTls, info.Security = &rsp.CommonNode, rsp, panel.Tls
		case "hysteria":
			rsp := &panel.HysteriaNode{}
			if json.Unmarshal(data, rsp) != nil {
				return
			}
			cm, info.Hysteria, info.Security = &rsp.CommonNode, rsp, panel.Tls
		case "hysteria2":
			rsp := &panel.Hysteria2Node{}
			if json.Unmarshal(data, rsp) != nil {
				return
			}
			cm, info.Hysteria2, info.Security = &rsp.CommonNode, rsp, panel.Tls
		}
		if cm.ServerPort < 1 || cm.ServerPort > 65535 {
			return // GetNodeInfo rejects these before cores see them
		}
		info.Common = cm
		opts := &conf.Options{
			ListenIP:    "127.0.0.1",
			CertConfig:  &conf.CertConfig{CertMode: "none"},
			SingOptions: conf.NewSingOptions(),
		}
		in, err := getInboundOptions("fuzz", info, opts)
		if err != nil {
			return
		}
		switch o := in.Options.(type) {
		case *option.VLESSInboundOptions:
			checkTransport(t, o.Transport)
			checkReality(t, o.TLS)
		case *option.VMessInboundOptions:
			checkTransport(t, o.Transport)
			checkReality(t, o.TLS)
		case *option.TrojanInboundOptions:
			checkTransport(t, o.Transport)
		case *option.HysteriaInboundOptions:
			if o.UpMbps < 0 || o.DownMbps < 0 || o.UpMbps > panel.MaxMbps || o.DownMbps > panel.MaxMbps {
				t.Fatalf("hysteria mbps out of range: %d/%d", o.UpMbps, o.DownMbps)
			}
		case *option.Hysteria2InboundOptions:
			if o.UpMbps < 0 || o.DownMbps < 0 || o.UpMbps > panel.MaxMbps || o.DownMbps > panel.MaxMbps {
				t.Fatalf("hysteria2 mbps out of range: %d/%d", o.UpMbps, o.DownMbps)
			}
		}
	})
}

func checkTransport(t *testing.T, tr *option.V2RayTransportOptions) {
	t.Helper()
	if tr == nil {
		return
	}
	if tr.WebsocketOptions.MaxEarlyData > 1<<20 {
		t.Fatalf("MaxEarlyData wrapped/huge: %d", tr.WebsocketOptions.MaxEarlyData)
	}
}

func checkReality(t *testing.T, tls *option.InboundTLSOptions) {
	t.Helper()
	if tls != nil && tls.Reality != nil && tls.Reality.Handshake.ServerPort == 0 {
		t.Fatal("reality handshake port 0")
	}
}
