package sing

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"encoding/json"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/conf"
	"github.com/sagernet/sing-box/option"
	F "github.com/sagernet/sing/common/format"
	"github.com/sagernet/sing/common/json/badoption"
)

type HttpNetworkConfig struct {
	Header struct {
		Type     string           `json:"type"`
		Request  *json.RawMessage `json:"request"`
		Response *json.RawMessage `json:"response"`
	} `json:"header"`
}

type HttpRequest struct {
	Version string   `json:"version"`
	Method  string   `json:"method"`
	Path    []string `json:"path"`
	Headers struct {
		Host []string `json:"Host"`
	} `json:"headers"`
}

type WsNetworkConfig struct {
	Path    string            `json:"path"`
	Headers map[string]string `json:"headers"`
}

type GrpcNetworkConfig struct {
	ServiceName string `json:"serviceName"`
}

type HttpupgradeNetworkConfig struct {
	Path string `json:"path"`
	Host string `json:"host"`
}

func getInboundOptions(tag string, info *panel.NodeInfo, c *conf.Options) (option.Inbound, error) {
	// Reject a node whose per-protocol struct is missing (illegal
	// core/protocol combination or a hand-built NodeInfo) instead
	// of panicking on a nil dereference below.
	if info == nil || info.Common == nil {
		return option.Inbound{}, fmt.Errorf("sing core: node %q has no common node info", tag)
	}
	switch info.Type {
	case "vmess", "vless":
		if info.VAllss == nil {
			return option.Inbound{}, fmt.Errorf("sing core: %s node %q missing v2ray params", info.Type, tag)
		}
	case "shadowsocks":
		if info.Shadowsocks == nil {
			return option.Inbound{}, fmt.Errorf("sing core: shadowsocks node %q missing params", tag)
		}
	case "trojan":
		if info.Trojan == nil {
			return option.Inbound{}, fmt.Errorf("sing core: trojan node %q missing params", tag)
		}
	case "tuic":
		if info.Tuic == nil {
			return option.Inbound{}, fmt.Errorf("sing core: tuic node %q missing params", tag)
		}
	case "anytls":
		if info.AnyTls == nil {
			return option.Inbound{}, fmt.Errorf("sing core: anytls node %q missing params", tag)
		}
	case "hysteria":
		if info.Hysteria == nil {
			return option.Inbound{}, fmt.Errorf("sing core: hysteria node %q missing params", tag)
		}
	case "hysteria2":
		if info.Hysteria2 == nil {
			return option.Inbound{}, fmt.Errorf("sing core: hysteria2 node %q missing params", tag)
		}
	default:
		return option.Inbound{}, fmt.Errorf("sing core does not support node type %q", info.Type)
	}
	// Parse flat per-core options when Core was omitted; options
	// parsed for another core fall back to defaults.
	if err := c.EnsureCoreOptions("sing"); err != nil {
		return option.Inbound{}, fmt.Errorf("unmarshal option error: %s", err)
	}
	listenIP := strings.TrimSpace(c.ListenIP)
	if len(listenIP) >= 2 && listenIP[0] == '[' && listenIP[len(listenIP)-1] == ']' {
		listenIP = listenIP[1 : len(listenIP)-1]
	}
	if listenIP == "" {
		listenIP = "0.0.0.0"
	}
	addr, err := netip.ParseAddr(listenIP)
	if err != nil {
		return option.Inbound{}, fmt.Errorf("invalid ListenIP %q for sing core: must be an IP address", c.ListenIP)
	}
	listen := option.ListenOptions{
		Listen:      (*badoption.Addr)(&addr),
		ListenPort:  uint16(info.Common.ServerPort),
		TCPFastOpen: c.SingOptions.TCPFastOpen,
	}
	var multiplex *option.InboundMultiplexOptions
	if c.SingOptions.Multiplex != nil {
		multiplexOption := option.InboundMultiplexOptions{
			Enabled: c.SingOptions.Multiplex.Enabled,
			Padding: c.SingOptions.Multiplex.Padding,
			Brutal: &option.BrutalOptions{
				Enabled:  c.SingOptions.Multiplex.Brutal.Enabled,
				UpMbps:   c.SingOptions.Multiplex.Brutal.UpMbps,
				DownMbps: c.SingOptions.Multiplex.Brutal.DownMbps,
			},
		}
		multiplex = &multiplexOption
	}
	var tls option.InboundTLSOptions
	switch info.Security {
	case panel.Tls:
		if c.CertConfig == nil {
			return option.Inbound{}, fmt.Errorf("CertConfig is null for TLS node %q", tag)
		}
		switch c.CertConfig.CertMode {
		case "none", "":
			break // disable
		default:
			tls.Enabled = true
			tls.CertificatePath = c.CertConfig.ExpandedCertFile()
			tls.KeyPath = c.CertConfig.ExpandedKeyFile()
		}
	case panel.Reality:
		tls.Enabled = true
		v := info.VAllss
		tls.ServerName = v.TlsSettings.ServerName
		port, _ := strconv.Atoi(v.TlsSettings.ServerPort)
		if port < 1 || port > 65535 {
			port = 443
		}
		var dest string
		if v.TlsSettings.Dest != "" {
			dest = v.TlsSettings.Dest
		} else {
			dest = tls.ServerName
		}

		mtd, _ := time.ParseDuration(v.RealityConfig.MaxTimeDiff)
		tls.Reality = &option.InboundRealityOptions{
			Enabled:    true,
			ShortID:    []string{v.TlsSettings.ShortId},
			PrivateKey: v.TlsSettings.PrivateKey,
			Xver:       uint8(min(v.TlsSettings.Xver, 255)), // panel uint64 must not wrap
			Handshake: option.InboundRealityHandshakeOptions{
				ServerOptions: option.ServerOptions{
					Server:     dest,
					ServerPort: uint16(port),
				},
			},
			MaxTimeDifference: badoption.Duration(mtd),
		}
	}
	in := option.Inbound{
		Tag: tag,
	}
	switch info.Type {
	case "vmess", "vless":
		n := info.VAllss
		t := option.V2RayTransportOptions{
			Type: n.Network,
		}
		switch n.Network {
		case "tcp":
			if len(n.NetworkSettings) != 0 {
				network := HttpNetworkConfig{}
				err := json.Unmarshal(n.NetworkSettings, &network)
				if err != nil {
					return option.Inbound{}, fmt.Errorf("decode NetworkSettings error: %s", err)
				}
				//Todo fix http options
				if network.Header.Type == "http" {
					t.Type = network.Header.Type
					var request HttpRequest
					if network.Header.Request != nil {
						err = json.Unmarshal(*network.Header.Request, &request)
						if err != nil {
							return option.Inbound{}, fmt.Errorf("decode HttpRequest error: %s", err)
						}
						t.HTTPOptions.Host = request.Headers.Host
						if len(request.Path) > 0 {
							t.HTTPOptions.Path = request.Path[0]
						}
						t.HTTPOptions.Method = request.Method
					}
				} else {
					t.Type = ""
				}
			} else {
				t.Type = ""
			}
		case "ws":
			var (
				path    string
				ed      int
				headers map[string]badoption.Listable[string]
			)
			if len(n.NetworkSettings) != 0 {
				network := WsNetworkConfig{}
				err := json.Unmarshal(n.NetworkSettings, &network)
				if err != nil {
					return option.Inbound{}, fmt.Errorf("decode NetworkSettings error: %s", err)
				}
				var u *url.URL
				u, err = url.Parse(network.Path)
				if err != nil {
					return option.Inbound{}, fmt.Errorf("parse path error: %s", err)
				}
				path = u.Path
				ed, _ = strconv.Atoi(u.Query().Get("ed"))
				if ed < 0 {
					ed = 0
				}
				if ed > 1<<20 {
					// uint32(ed) below would wrap for ed > 2^32;
					// 1MiB early data is already far beyond use.
					ed = 1 << 20
				}
				headers = make(map[string]badoption.Listable[string], len(network.Headers))
				for k, v := range network.Headers {
					headers[k] = badoption.Listable[string]{
						v,
					}
				}
			}
			t.WebsocketOptions = option.V2RayWebsocketOptions{
				Path:                path,
				EarlyDataHeaderName: "Sec-WebSocket-Protocol",
				MaxEarlyData:        uint32(ed),
				Headers:             headers,
			}
		case "grpc":
			network := GrpcNetworkConfig{}
			if len(n.NetworkSettings) != 0 {
				err := json.Unmarshal(n.NetworkSettings, &network)
				if err != nil {
					return option.Inbound{}, fmt.Errorf("decode NetworkSettings error: %s", err)
				}
			}
			t.GRPCOptions = option.V2RayGRPCOptions{
				ServiceName: network.ServiceName,
			}
		case "httpupgrade":
			network := HttpupgradeNetworkConfig{}
			if len(n.NetworkSettings) != 0 {
				err := json.Unmarshal(n.NetworkSettings, &network)
				if err != nil {
					return option.Inbound{}, fmt.Errorf("decode NetworkSettings error: %s", err)
				}
			}
			t.HTTPUpgradeOptions = option.V2RayHTTPUpgradeOptions{
				Path: network.Path,
				Host: network.Host,
			}
		}
		if info.Type == "vless" {
			in.Type = "vless"
			in.Options = &option.VLESSInboundOptions{
				ListenOptions: listen,
				InboundTLSOptionsContainer: option.InboundTLSOptionsContainer{
					TLS: &tls,
				},
				Transport: &t,
				Multiplex: multiplex,
			}
		} else {
			in.Type = "vmess"
			in.Options = &option.VMessInboundOptions{
				ListenOptions: listen,
				InboundTLSOptionsContainer: option.InboundTLSOptionsContainer{
					TLS: &tls,
				},
				Transport: &t,
				Multiplex: multiplex,
			}
		}
	case "shadowsocks":
		in.Type = "shadowsocks"
		n := info.Shadowsocks
		var keyLength int
		switch n.Cipher {
		case "2022-blake3-aes-128-gcm":
			keyLength = 16
		case "2022-blake3-aes-256-gcm", "2022-blake3-chacha20-poly1305":
			keyLength = 32
		default:
			keyLength = 16
		}
		ssoption := &option.ShadowsocksInboundOptions{
			ListenOptions: listen,
			Method:        n.Cipher,
			Multiplex:     multiplex,
		}
		p := make([]byte, keyLength)
		if _, err := rand.Read(p); err != nil {
			return option.Inbound{}, fmt.Errorf("generate random password error: %s", err)
		}
		randomPasswd := string(p)
		if strings.Contains(n.Cipher, "2022") {
			ssoption.Password = n.ServerKey
			randomPasswd = base64.StdEncoding.EncodeToString([]byte(randomPasswd))
		}
		ssoption.Users = []option.ShadowsocksUser{{
			Password: randomPasswd,
		}}
		in.Options = ssoption
	case "trojan":
		n := info.Trojan
		t := option.V2RayTransportOptions{
			Type: n.Network,
		}
		switch n.Network {
		case "tcp":
			t.Type = ""
		case "ws":
			var (
				path    string
				ed      int
				headers map[string]badoption.Listable[string]
			)
			if len(n.NetworkSettings) != 0 {
				network := WsNetworkConfig{}
				err := json.Unmarshal(n.NetworkSettings, &network)
				if err != nil {
					return option.Inbound{}, fmt.Errorf("decode NetworkSettings error: %s", err)
				}
				var u *url.URL
				u, err = url.Parse(network.Path)
				if err != nil {
					return option.Inbound{}, fmt.Errorf("parse path error: %s", err)
				}
				path = u.Path
				ed, _ = strconv.Atoi(u.Query().Get("ed"))
				if ed < 0 {
					ed = 0
				}
				if ed > 1<<20 {
					// uint32(ed) below would wrap for ed > 2^32;
					// 1MiB early data is already far beyond use.
					ed = 1 << 20
				}
				headers = make(map[string]badoption.Listable[string], len(network.Headers))
				for k, v := range network.Headers {
					headers[k] = badoption.Listable[string]{
						v,
					}
				}
			}
			t.WebsocketOptions = option.V2RayWebsocketOptions{
				Path:                path,
				EarlyDataHeaderName: "Sec-WebSocket-Protocol",
				MaxEarlyData:        uint32(ed),
				Headers:             headers,
			}
		case "grpc":
			network := GrpcNetworkConfig{}
			if len(n.NetworkSettings) != 0 {
				err := json.Unmarshal(n.NetworkSettings, &network)
				if err != nil {
					return option.Inbound{}, fmt.Errorf("decode NetworkSettings error: %s", err)
				}
			}
			t.GRPCOptions = option.V2RayGRPCOptions{
				ServiceName: network.ServiceName,
			}
		default:
			t.Type = ""
		}
		in.Type = "trojan"
		trojanoption := &option.TrojanInboundOptions{
			ListenOptions: listen,
			InboundTLSOptionsContainer: option.InboundTLSOptionsContainer{
				TLS: &tls,
			},
			Transport: &t,
			Multiplex: multiplex,
		}
		if c.SingOptions.FallBackConfigs != nil {
			// fallback handling
			fallback := c.SingOptions.FallBackConfigs.FallBack
			fallbackPort, err := strconv.Atoi(fallback.ServerPort)
			if err == nil && fallbackPort >= 1 && fallbackPort <= 65535 {
				trojanoption.Fallback = &option.ServerOptions{
					Server:     fallback.Server,
					ServerPort: uint16(fallbackPort),
				}
			}
			fallbackForALPNMap := c.SingOptions.FallBackConfigs.FallBackForALPN
			fallbackForALPN := make(map[string]*option.ServerOptions, len(fallbackForALPNMap))
			if err := processFallback(c, fallbackForALPN); err == nil {
				trojanoption.FallbackForALPN = fallbackForALPN
			}
		}
		in.Options = trojanoption
	case "tuic":
		in.Type = "tuic"
		tls.ALPN = append(tls.ALPN, "h3")
		in.Options = &option.TUICInboundOptions{
			ListenOptions:     listen,
			CongestionControl: info.Tuic.CongestionControl,
			ZeroRTTHandshake:  info.Tuic.ZeroRTTHandshake,
			InboundTLSOptionsContainer: option.InboundTLSOptionsContainer{
				TLS: &tls,
			},
		}
	case "anytls":
		in.Type = "anytls"
		in.Options = &option.AnyTLSInboundOptions{
			ListenOptions: listen,
			PaddingScheme: info.AnyTls.PaddingScheme,
			InboundTLSOptionsContainer: option.InboundTLSOptionsContainer{
				TLS: &tls,
			},
		}
	case "hysteria":
		in.Type = "hysteria"
		in.Options = &option.HysteriaInboundOptions{
			ListenOptions: listen,
			UpMbps:        panel.ClampMbps(info.Hysteria.UpMbps),
			DownMbps:      panel.ClampMbps(info.Hysteria.DownMbps),
			Obfs:          info.Hysteria.Obfs,
			InboundTLSOptionsContainer: option.InboundTLSOptionsContainer{
				TLS: &tls,
			},
		}
	case "hysteria2":
		in.Type = "hysteria2"
		var obfs *option.Hysteria2Obfs
		if info.Hysteria2.ObfsType != "" && info.Hysteria2.ObfsPassword != "" {
			obfs = &option.Hysteria2Obfs{
				Type:     info.Hysteria2.ObfsType,
				Password: info.Hysteria2.ObfsPassword,
			}
		} else if info.Hysteria2.ObfsType != "" {
			obfs = &option.Hysteria2Obfs{
				Type:     "salamander",
				Password: info.Hysteria2.ObfsType,
			}
		}
		in.Options = &option.Hysteria2InboundOptions{
			ListenOptions:         listen,
			UpMbps:                panel.ClampMbps(info.Hysteria2.UpMbps),
			DownMbps:              panel.ClampMbps(info.Hysteria2.DownMbps),
			IgnoreClientBandwidth: info.Hysteria2.Ignore_Client_Bandwidth,
			Obfs:                  obfs,
			InboundTLSOptionsContainer: option.InboundTLSOptionsContainer{
				TLS: &tls,
			},
		}
	}
	return in, nil
}

func (b *Sing) AddNode(tag string, info *panel.NodeInfo, config *conf.Options) error {
	if info == nil {
		return fmt.Errorf("sing core: node %q has no node info", tag)
	}
	if err := b.applySendIP(tag, config.SendIP); err != nil {
		return err
	}
	if len(info.RawDNS.DNSJson) != 0 || len(info.RawDNS.DNSMap) != 0 {
		// sing DNS is fixed at box creation; panel DNS routes
		// cannot be applied per node. Warn instead of silently
		// dropping them (use Sing OriginalPath static config).
		b.logFactory.NewLogger("v2bx").Warn("panel DNS routes ignored on sing core for node ", tag)
	}
	c, err := getInboundOptions(tag, info, config)
	if err != nil {
		return err
	}
	in := b.box.Inbound()
	// Idempotent retry: an inbound with this tag already exists (e.g.
	// a previous AddNode succeeded but a later step failed). Creating
	// again would fail with "duplicate inbound tag" and leak the
	// freshly constructed inbound.
	if _, found := in.Get(tag); !found {
		err = in.Create(
			b.ctx,
			b.box.Router(),
			b.logFactory.NewLogger(F.ToString("inbound/", c.Type, "[", tag, "]")),
			tag,
			c.Type,
			c.Options,
		)
		if err != nil {
			if !strings.Contains(err.Error(), "duplicate inbound tag") {
				b.clearSendIP(tag)
				return fmt.Errorf("add inbound error: %s", err)
			}
		}
	}
	// nodeReportMinTrafficBytes is read by GetUserTrafficSlice under
	// mapLock; write it under the same lock (concurrent plain-map
	// read/write is a fatal runtime error), and only once the node
	// actually exists.
	b.users.mapLock.Lock()
	b.nodeReportMinTrafficBytes[tag] = config.ReportMinTraffic * 1024
	b.users.mapLock.Unlock()
	return nil
}

// DelNode is idempotent and always cleans up per-node local state:
// uidMap entries, the traffic counter and the report threshold.
// Without this they leaked on every node reload, and stale uidMap
// entries could misattribute traffic if the tag was reused. A missing
// inbound (os.ErrInvalid from the manager) is not an error, so
// retrying a partially completed delete cannot get stuck; other
// removal errors are reported after cleanup (the manager unregisters
// the inbound before closing it, so a retry would see it as gone).
func (b *Sing) DelNode(tag string) error {
	if tag == "" {
		return fmt.Errorf("delete inbound error: empty tag")
	}
	in := b.box.Inbound()
	err := in.Remove(tag)
	if errors.Is(err, os.ErrInvalid) {
		err = nil
	}
	b.users.mapLock.Lock()
	prefix := tag + "|"
	for key := range b.users.uidMap {
		if strings.HasPrefix(key, prefix) {
			delete(b.users.uidMap, key)
		}
	}
	delete(b.nodeReportMinTrafficBytes, tag)
	b.users.mapLock.Unlock()
	b.clearSendIP(tag)
	b.hookServer.counter.Delete(tag)
	if err != nil {
		return fmt.Errorf("delete inbound error: %s", err)
	}
	return nil
}

// applySendIP pins this node's egress to config.SendIP via a
// per-node direct outbound with inet4/6_bind_address, routed by
// the fork's inbound->outbound pinning. Previously SendIP was
// warn-ignored on sing, so egress silently used the default
// source address. "origin"/"srcip" (xray sendThrough values
// meaning the client's own address) cannot be bound locally and
// are rejected instead of silently unpinned.
func (b *Sing) applySendIP(tag string, sendIP string) error {
	if sendIP == "" {
		b.clearSendIP(tag)
		return nil
	}
	if sendIP == "origin" || sendIP == "srcip" {
		return fmt.Errorf("sing core: SendIP %q is not supported (use a local IP address)", sendIP)
	}
	addr, err := netip.ParseAddr(sendIP)
	if err != nil {
		return fmt.Errorf("sing core: invalid SendIP %q", sendIP)
	}
	b.users.mapLock.Lock()
	current := b.sendIPOutbounds[tag]
	b.users.mapLock.Unlock()
	outTag := "v2bx-sendip-" + tag
	if current == sendIP {
		if _, found := b.box.Outbound().Outbound(outTag); found {
			b.box.Router().SetInboundOutbound(tag, outTag)
			return nil
		}
	}
	// Changed or missing: replace the outbound.
	b.clearSendIP(tag)
	opts := &option.DirectOutboundOptions{}
	opts.InetBindStrict = true
	bind := badoption.Addr(addr)
	if addr.Is4() {
		opts.Inet4BindAddress = &bind
	} else {
		opts.Inet6BindAddress = &bind
	}
	if err := b.box.Outbound().Create(b.ctx, b.box.Router(),
		b.logFactory.NewLogger(F.ToString("outbound/direct[", outTag, "]")),
		outTag, "direct", opts); err != nil {
		return fmt.Errorf("sing core: create SendIP outbound error: %s", err)
	}
	b.users.mapLock.Lock()
	b.sendIPOutbounds[tag] = sendIP
	b.users.mapLock.Unlock()
	b.box.Router().SetInboundOutbound(tag, outTag)
	return nil
}

func (b *Sing) clearSendIP(tag string) {
	b.box.Router().SetInboundOutbound(tag, "")
	b.users.mapLock.Lock()
	_, tracked := b.sendIPOutbounds[tag]
	delete(b.sendIPOutbounds, tag)
	b.users.mapLock.Unlock()
	if tracked {
		_ = b.box.Outbound().Remove("v2bx-sendip-" + tag)
	}
}
