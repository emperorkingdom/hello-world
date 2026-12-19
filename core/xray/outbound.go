package xray

import (
	"fmt"
	"net/netip"
	"strings"

	"encoding/json"

	conf2 "github.com/emperorkingdom/hello-world/conf"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/infra/conf"
)

// BuildOutbound build freedom outbund config for addoutbound
func buildOutbound(config *conf2.Options, tag string) (*core.OutboundHandlerConfig, error) {
	outboundDetourConfig := &conf.OutboundDetourConfig{}
	outboundDetourConfig.Protocol = "freedom"
	outboundDetourConfig.Tag = tag

	// Build Send IP address. An unspecified SendIP (0.0.0.0 / ::,
	// the historical default) is not a source address: xray treats
	// 0.0.0.0 as "no gateway" when dialing, but its IPv4 family
	// still restricted DNS lookups to A records only (and :: to
	// AAAA only), so IPv6-only destinations failed with EnableDNS
	// on. conf.normalizeIPs already maps these to ""; guard here
	// for programmatically built Options.
	sendIP := effectiveSendIP(config.SendIP)
	if sendIP != "" {
		outboundDetourConfig.SendThrough = &sendIP
	}

	// Freedom Protocol setting. EnableDNS with the default
	// DNSType ("AsIs") used to be a no-op: the strategy stayed
	// AsIs and domains were resolved by the system dialer, never
	// by xray's DNS. EnableDNS now implies UseIP unless a real
	// strategy was configured.
	domainStrategy := effectiveDomainStrategy(config.XrayOptions)
	proxySetting := &conf.FreedomConfig{
		DomainStrategy: domainStrategy,
	}
	var setting json.RawMessage
	setting, err := json.Marshal(proxySetting)
	if err != nil {
		return nil, fmt.Errorf("marshal proxy config error: %s", err)
	}
	outboundDetourConfig.Settings = &setting
	return outboundDetourConfig.Build()
}

// effectiveSendIP maps an unspecified SendIP to "" (unset); see
// buildOutbound for why.
func effectiveSendIP(sendIP string) string {
	sendIP = strings.TrimSpace(sendIP)
	if addr, err := netip.ParseAddr(strings.Trim(sendIP, "[]")); err == nil && addr.IsUnspecified() {
		return ""
	}
	return sendIP
}

// effectiveDomainStrategy: EnableDNS implies UseIP unless a real
// strategy was configured (the default DNSType "AsIs" previously
// made EnableDNS a no-op).
func effectiveDomainStrategy(o *conf2.XrayOptions) string {
	if o == nil || !o.EnableDNS {
		return "Asis"
	}
	if t := strings.TrimSpace(o.DNSType); t != "" && !strings.EqualFold(t, "AsIs") {
		return t
	}
	return "UseIP"
}
