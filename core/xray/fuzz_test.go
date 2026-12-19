package xray

import (
	"encoding/json"
	"testing"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/conf"
)

// FuzzXrayBuildInbound turns arbitrary panel protocol-settings JSON
// (vmess/vless/trojan/shadowsocks) into an xray inbound config.
// Must never panic, whatever network/tls/encryption settings the
// panel sends.
func FuzzXrayBuildInbound(f *testing.F) {
	seeds := []string{
		`{"server_port":443,"tls":2,"network":"tcp","tls_settings":{"server_name":"a","dest":"b:443","server_port":"443","short_id":"ab","private_key":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","xver":"1"},"flow":"xtls-rprx-vision"}`,
		`{"server_port":443,"tls":1,"network":"ws","network_settings":{"path":"/x","headers":{"Host":"h"}}}`,
		`{"server_port":443,"network":"grpc","network_settings":{"serviceName":"svc","multiMode":true}}`,
		`{"server_port":443,"network":"httpupgrade","network_settings":{"path":"/p","host":"h"}}`,
		`{"server_port":443,"network":"xhttp","network_settings":{"path":"/p","mode":"stream-up","extra":{"xmux":{"maxConcurrency":16}}}}`,
		`{"server_port":443,"network":"tcp","network_settings":{"header":{"type":"http"}}}`,
		`{"server_port":443,"cipher":"2022-blake3-aes-256-gcm","server_key":"aGVsbG8td29ybGQtaGVsbG8td29ybGQtaGVsbG8="}`,
		`{"server_port":443,"cipher":"aes-128-gcm"}`,
		`{"server_port":443,"network":"ws","networkSettings":{"path":"/x"}}`,
		`{"server_port":443,"encryption":"mlkem768x25519plus.native.0rtt","encryption_settings":{"mode":"native","ticket":"t","server_padding":"100-111-1111","private_key":"k"}}`,
		`{"server_port":70000,"network":"ws"}`,
		`{"server_port":443,"tls":99,"network":"bogus","network_settings":[1,2,3]}`,
	}
	types := []string{"vless", "vmess", "trojan", "shadowsocks"}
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
		case "trojan":
			rsp := &panel.TrojanNode{}
			if json.Unmarshal(data, rsp) != nil {
				return
			}
			cm, info.Trojan, info.Security = &rsp.CommonNode, rsp, panel.Tls
		case "shadowsocks":
			rsp := &panel.ShadowsocksNode{}
			if json.Unmarshal(data, rsp) != nil {
				return
			}
			cm, info.Shadowsocks = &rsp.CommonNode, rsp
		}
		if cm.ServerPort < 1 || cm.ServerPort > 65535 {
			return
		}
		info.Common = cm
		opts := &conf.Options{
			ListenIP:    "127.0.0.1",
			CertConfig:  &conf.CertConfig{CertMode: "none"},
			XrayOptions: conf.NewXrayOptions(),
		}
		_, _ = buildInbound(opts, info, "fuzz")
	})
}
