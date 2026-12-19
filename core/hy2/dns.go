package hy2

import (
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/apernet/hysteria/extras/v2/outbounds"
	"github.com/emperorkingdom/hello-world/api/panel"
	"go.uber.org/zap"
)

// Panel DNS routes (action=dns) on the hysteria2 core.
//
// The panel speaks xray DNS semantics: each route says "domains X are
// resolved by DNS server Y". Hysteria2 has no built-in per-domain
// resolver, but its PluggableOutbound pipeline is exactly the right
// hook: a resolver stage fills AddrEx.ResolveInfo and the direct
// outbound dials those IPs. So we insert one dispatch stage in front
// of the existing chain:
//
//	matched domain   -> panel resolver -> gate -> ACL/direct outbound
//	unmatched domain -> existing chain unchanged (config resolver /
//	                    system / ACL), byte-for-byte the old path
//
// The gate is the stability valve: if the panel resolver yields no IP
// (timeout, NXDOMAIN, bad server), the request falls back to the
// existing chain instead of failing, mirroring xray trying its next
// server. A bad panel DNS entry can therefore only add latency to the
// domains it matches, never break the node.
//
// With no panel DNS (the current production state) nothing is
// inserted and behaviour is identical to before.
//
// Unsupported xray-isms are skipped with a warning, never fatal:
// geosite:/ext: domain rules, fakedns/quic/h2c server addresses,
// expectedIPs/unexpectedIPs, extra default servers beyond the first.

const panelDNSTimeout = 2 * time.Second

type domainMatcher struct {
	kind  string // "domain" (suffix), "full", "keyword", "regexp"
	value string // lower-cased, except regexp pattern as-is
	re    *regexp.Regexp
}

func (m domainMatcher) match(host string) bool {
	switch m.kind {
	case "domain":
		return host == m.value || strings.HasSuffix(host, "."+m.value)
	case "full":
		return host == m.value
	case "keyword":
		return strings.Contains(host, m.value)
	case "regexp":
		return m.re.MatchString(host)
	}
	return false
}

// compileDomainMatcher parses one xray domain rule. plainExact
// distinguishes hosts keys (plain = exact host) from server domain
// rules (plain = keyword substring, xray Domain_Plain).
func compileDomainMatcher(rule string, plainExact bool) (domainMatcher, error) {
	rule = strings.TrimSpace(rule)
	if rule == "" {
		return domainMatcher{}, fmt.Errorf("empty domain rule")
	}
	normalize := func(s string) string {
		return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
	}
	switch {
	case strings.HasPrefix(rule, "domain:"):
		v := normalize(rule[len("domain:"):])
		if v == "" {
			return domainMatcher{}, fmt.Errorf("empty domain rule %q", rule)
		}
		return domainMatcher{kind: "domain", value: v}, nil
	case strings.HasPrefix(rule, "full:"):
		v := normalize(rule[len("full:"):])
		if v == "" {
			return domainMatcher{}, fmt.Errorf("empty domain rule %q", rule)
		}
		return domainMatcher{kind: "full", value: v}, nil
	case strings.HasPrefix(rule, "keyword:"):
		v := normalize(rule[len("keyword:"):])
		if v == "" {
			return domainMatcher{}, fmt.Errorf("empty domain rule %q", rule)
		}
		return domainMatcher{kind: "keyword", value: v}, nil
	case strings.HasPrefix(rule, "regexp:"):
		pat := rule[len("regexp:"):]
		re, err := regexp.Compile("(?i)" + pat)
		if err != nil {
			return domainMatcher{}, fmt.Errorf("bad regexp domain rule %q: %w", rule, err)
		}
		return domainMatcher{kind: "regexp", value: pat, re: re}, nil
	case strings.HasPrefix(rule, "geosite:"), strings.HasPrefix(rule, "ext:"),
		strings.HasPrefix(rule, "ext-domain:"), strings.HasPrefix(rule, "dotless:"):
		return domainMatcher{}, fmt.Errorf("domain rule %q not supported on hysteria2 core", rule)
	default:
		if plainExact {
			return domainMatcher{kind: "full", value: normalize(rule)}, nil
		}
		return domainMatcher{kind: "keyword", value: normalize(rule)}, nil
	}
}

func compileDomainMatchers(rules []string, plainExact bool, logger *zap.Logger, what string) []domainMatcher {
	var out []domainMatcher
	for _, r := range rules {
		m, err := compileDomainMatcher(r, plainExact)
		if err != nil {
			logger.Warn("panel DNS: skipping domain rule",
				zap.String("what", what), zap.Error(err))
			continue
		}
		out = append(out, m)
	}
	return out
}

// panelResolverFactory builds the resolver stage for one panel DNS
// server address, wrapping next. Returns nil + error for addresses
// hysteria2 cannot speak.
func panelResolverFactory(address string, port int) (func(outbounds.PluggableOutbound) outbounds.PluggableOutbound, error) {
	address = strings.TrimSpace(address)
	if address == "" {
		return nil, fmt.Errorf("empty DNS server address")
	}
	lower := strings.ToLower(address)
	switch {
	case lower == "fakedns":
		return nil, fmt.Errorf("fakedns not supported on hysteria2 core")
	case lower == "localhost":
		return func(next outbounds.PluggableOutbound) outbounds.PluggableOutbound {
			return outbounds.NewSystemResolver(next)
		}, nil
	case strings.HasPrefix(lower, "https://"), strings.HasPrefix(lower, "https+local://"):
		url := "https://" + address[strings.Index(address, "://")+3:]
		return func(next outbounds.PluggableOutbound) outbounds.PluggableOutbound {
			return outbounds.NewDoHResolver(url, panelDNSTimeout, "", false, next)
		}, nil
	case strings.HasPrefix(lower, "tcp://"), strings.HasPrefix(lower, "tcp+local://"):
		addr := address[strings.Index(address, "://")+3:]
		if port > 0 {
			addr = withPort(addr, port)
		}
		return func(next outbounds.PluggableOutbound) outbounds.PluggableOutbound {
			return outbounds.NewStandardResolverTCP(addr, panelDNSTimeout, next)
		}, nil
	case strings.HasPrefix(lower, "tls://"):
		// Not an xray address form, but hy2 has a DoT resolver and
		// panels in the wild emit it; SNI defaults to the host.
		addr := address[strings.Index(address, "://")+3:]
		host := addr
		if h, _, err := net.SplitHostPort(addr); err == nil {
			host = h
		}
		if port > 0 {
			addr = withPort(addr, port)
		}
		sni := ""
		if net.ParseIP(strings.Trim(host, "[]")) == nil {
			sni = host
		}
		return func(next outbounds.PluggableOutbound) outbounds.PluggableOutbound {
			return outbounds.NewStandardResolverTLS(addr, panelDNSTimeout, sni, false, next)
		}, nil
	case strings.Contains(address, "://"):
		return nil, fmt.Errorf("DNS server address %q not supported on hysteria2 core", address)
	default:
		// Classic UDP DNS: bare IP/host, optionally host:port, or a
		// separate xray-style port field.
		addr := address
		if port > 0 {
			addr = withPort(addr, port)
		}
		return func(next outbounds.PluggableOutbound) outbounds.PluggableOutbound {
			return outbounds.NewStandardResolverUDP(addr, panelDNSTimeout, next)
		}, nil
	}
}

func withPort(addr string, port int) string {
	if _, _, err := net.SplitHostPort(addr); err == nil {
		return addr // already has a port; it wins
	}
	return net.JoinHostPort(strings.Trim(addr, "[]"), strconv.Itoa(port))
}

type panelDNSRule struct {
	matchers []domainMatcher
	resolver outbounds.PluggableOutbound // panel resolver -> gate
	desc     string
}

type panelDNSHost struct {
	matcher domainMatcher
	ip      net.IP
}

// panelDNSOutbound is the dispatch stage. fallback is the chain that
// existed before panel DNS (config resolver / system / ACL / direct);
// base is the ACL-or-direct stage the panel resolver feeds into,
// bypassing the config resolver so it cannot overwrite ResolveInfo.
type panelDNSOutbound struct {
	rules    []panelDNSRule
	hosts    []panelDNSHost
	real     outbounds.PluggableOutbound // ACL-or-direct stage
	fallback outbounds.PluggableOutbound
	logger   *zap.Logger
}

// dnsGate sits between a panel resolver and the real outbound. With a
// resolved IP it passes through; without one it clears ResolveInfo
// and replays the request down the fallback chain.
type dnsGate struct {
	real     outbounds.PluggableOutbound
	fallback outbounds.PluggableOutbound
	logger   *zap.Logger
	desc     string
}

func (g *dnsGate) route(reqAddr *outbounds.AddrEx) outbounds.PluggableOutbound {
	if reqAddr.ResolveInfo != nil &&
		(reqAddr.ResolveInfo.IPv4 != nil || reqAddr.ResolveInfo.IPv6 != nil) {
		return g.real
	}
	var resolveErr error
	if reqAddr.ResolveInfo != nil {
		resolveErr = reqAddr.ResolveInfo.Err
	}
	g.logger.Warn("panel DNS resolution yielded no IP, falling back to default resolver",
		zap.String("host", reqAddr.Host),
		zap.String("server", g.desc),
		zap.Error(resolveErr))
	reqAddr.ResolveInfo = nil
	return g.fallback
}

func (g *dnsGate) TCP(reqAddr *outbounds.AddrEx) (net.Conn, error) {
	return g.route(reqAddr).TCP(reqAddr)
}

func (g *dnsGate) UDP(reqAddr *outbounds.AddrEx) (outbounds.UDPConn, error) {
	return g.route(reqAddr).UDP(reqAddr)
}

func (g *dnsGate) CheckUDP(reqAddr *outbounds.AddrEx) error {
	return g.route(reqAddr).CheckUDP(reqAddr)
}

func (o *panelDNSOutbound) dispatch(reqAddr *outbounds.AddrEx) outbounds.PluggableOutbound {
	host := strings.TrimSuffix(strings.ToLower(reqAddr.Host), ".")
	if net.ParseIP(host) != nil {
		return o.fallback // IP targets never match DNS rules
	}
	for _, h := range o.hosts {
		if h.matcher.match(host) {
			ip := h.ip
			return &staticResolveOutbound{ip: ip, next: o.real}
		}
	}
	for _, r := range o.rules {
		for _, m := range r.matchers {
			if m.match(host) {
				return r.resolver
			}
		}
	}
	return o.fallback
}

type staticResolveOutbound struct {
	ip   net.IP
	next outbounds.PluggableOutbound
}

func (s *staticResolveOutbound) apply(reqAddr *outbounds.AddrEx) {
	info := &outbounds.ResolveInfo{}
	if ip4 := s.ip.To4(); ip4 != nil {
		info.IPv4 = ip4
	} else {
		info.IPv6 = s.ip
	}
	reqAddr.ResolveInfo = info
}

func (s *staticResolveOutbound) TCP(reqAddr *outbounds.AddrEx) (net.Conn, error) {
	s.apply(reqAddr)
	return s.next.TCP(reqAddr)
}

func (s *staticResolveOutbound) UDP(reqAddr *outbounds.AddrEx) (outbounds.UDPConn, error) {
	s.apply(reqAddr)
	return s.next.UDP(reqAddr)
}

func (s *staticResolveOutbound) CheckUDP(reqAddr *outbounds.AddrEx) error {
	s.apply(reqAddr)
	return s.next.CheckUDP(reqAddr)
}

func (o *panelDNSOutbound) TCP(reqAddr *outbounds.AddrEx) (net.Conn, error) {
	return o.dispatch(reqAddr).TCP(reqAddr)
}

func (o *panelDNSOutbound) UDP(reqAddr *outbounds.AddrEx) (outbounds.UDPConn, error) {
	return o.dispatch(reqAddr).UDP(reqAddr)
}

func (o *panelDNSOutbound) CheckUDP(reqAddr *outbounds.AddrEx) error {
	return o.dispatch(reqAddr).CheckUDP(reqAddr)
}

// parsedPanelDNS is the intermediate form shared by DNSMap and
// DNSJson before resolvers are wired to the outbound chain.
type parsedPanelDNS struct {
	rules []struct {
		matchers []domainMatcher
		address  string
		port     int
	}
	hosts []panelDNSHost
	// defaultAddress is a DNSJson server without domains: xray's
	// fallback server. Empty for DNSMap (unmatched keeps the
	// existing chain, same spirit as xray's prepended defaults
	// without forcing 1.1.1.1 on the node).
	defaultAddress string
	defaultPort    int
}

func parsePanelDNSMap(dnsMap map[string]map[string]interface{}, logger *zap.Logger) *parsedPanelDNS {
	keys := make([]string, 0, len(dnsMap))
	for k := range dnsMap {
		keys = append(keys, k)
	}
	// Keys are route indexes; numeric order = panel order, first
	// match wins.
	sort.Slice(keys, func(i, j int) bool {
		ni, ei := strconv.Atoi(keys[i])
		nj, ej := strconv.Atoi(keys[j])
		if ei == nil && ej == nil {
			return ni < nj
		}
		return keys[i] < keys[j]
	})
	p := &parsedPanelDNS{}
	for _, k := range keys {
		entry := dnsMap[k]
		address, _ := entry["address"].(string)
		var domains []string
		switch d := entry["domains"].(type) {
		case []string:
			domains = d
		case []interface{}:
			for _, v := range d {
				if s, ok := v.(string); ok {
					domains = append(domains, s)
				}
			}
		}
		if strings.TrimSpace(address) == "" || len(domains) == 0 {
			logger.Warn("panel DNS: skipping route with empty address/domains",
				zap.String("route", k))
			continue
		}
		matchers := compileDomainMatchers(domains, false, logger, "route "+k)
		if len(matchers) == 0 {
			continue
		}
		p.rules = append(p.rules, struct {
			matchers []domainMatcher
			address  string
			port     int
		}{matchers, address, 0})
	}
	return p
}

type xrayDNSConfig struct {
	Servers []json.RawMessage          `json:"servers"`
	Hosts   map[string]json.RawMessage `json:"hosts"`
}

type xrayDNSServer struct {
	Address       string   `json:"address"`
	Port          int      `json:"port"`
	Domains       []string `json:"domains"`
	ExpectedIPs   []string `json:"expectedIPs"`
	UnexpectedIPs []string `json:"unexpectedIPs"`
}

func parsePanelDNSJson(raw []byte, logger *zap.Logger) *parsedPanelDNS {
	var cfg xrayDNSConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		logger.Warn("panel DNS: bad DNS JSON, ignoring panel DNS", zap.Error(err))
		return &parsedPanelDNS{}
	}
	p := &parsedPanelDNS{}
	for i, rawServer := range cfg.Servers {
		var srv xrayDNSServer
		var plain string
		if err := json.Unmarshal(rawServer, &plain); err == nil {
			srv.Address = plain
		} else if err := json.Unmarshal(rawServer, &srv); err != nil {
			logger.Warn("panel DNS: skipping unparsable server entry",
				zap.Int("index", i), zap.Error(err))
			continue
		}
		if strings.TrimSpace(srv.Address) == "" {
			logger.Warn("panel DNS: skipping server with empty address", zap.Int("index", i))
			continue
		}
		if len(srv.ExpectedIPs) > 0 || len(srv.UnexpectedIPs) > 0 {
			logger.Warn("panel DNS: expectedIPs/unexpectedIPs not supported on hysteria2 core, ignoring that filter",
				zap.String("address", srv.Address))
		}
		if len(srv.Domains) == 0 {
			if p.defaultAddress == "" {
				p.defaultAddress, p.defaultPort = srv.Address, srv.Port
			} else {
				logger.Warn("panel DNS: extra default server ignored (only first is used)",
					zap.String("address", srv.Address))
			}
			continue
		}
		matchers := compileDomainMatchers(srv.Domains, false, logger, "server "+srv.Address)
		if len(matchers) == 0 {
			continue
		}
		p.rules = append(p.rules, struct {
			matchers []domainMatcher
			address  string
			port     int
		}{matchers, srv.Address, srv.Port})
	}
	// Deterministic host order.
	hostKeys := make([]string, 0, len(cfg.Hosts))
	for k := range cfg.Hosts {
		hostKeys = append(hostKeys, k)
	}
	sort.Strings(hostKeys)
	for _, k := range hostKeys {
		m, err := compileDomainMatcher(k, true)
		if err != nil {
			logger.Warn("panel DNS: skipping hosts entry", zap.Error(err))
			continue
		}
		var ipStr string
		var ipList []string
		if err := json.Unmarshal(cfg.Hosts[k], &ipStr); err != nil {
			if err := json.Unmarshal(cfg.Hosts[k], &ipList); err == nil && len(ipList) > 0 {
				ipStr = ipList[0]
			}
		}
		ip := net.ParseIP(strings.TrimSpace(ipStr))
		if ip == nil {
			// xray also allows aliasing to another domain; not
			// mapped here.
			logger.Warn("panel DNS: hosts value is not an IP, skipping",
				zap.String("host", k), zap.String("value", ipStr))
			continue
		}
		p.hosts = append(p.hosts, panelDNSHost{matcher: m, ip: ip})
	}
	return p
}

// wrapPanelDNS inserts the panel DNS dispatch stage in front of the
// existing chain. base is the ACL-or-direct stage, fallback the full
// pre-existing chain (config resolver included). Returns fallback
// unchanged when there is no usable panel DNS.
func wrapPanelDNS(raw panel.RawDNS, base, fallback outbounds.PluggableOutbound, logger *zap.Logger) outbounds.PluggableOutbound {
	if len(raw.DNSJson) == 0 && len(raw.DNSMap) == 0 {
		return fallback
	}
	var parsed *parsedPanelDNS
	if len(raw.DNSJson) != 0 {
		if len(raw.DNSMap) != 0 {
			logger.Warn("panel DNS: both DNS JSON and DNS routes present, JSON wins (xray semantics)")
		}
		parsed = parsePanelDNSJson(raw.DNSJson, logger)
	} else {
		parsed = parsePanelDNSMap(raw.DNSMap, logger)
	}

	// A DNSJson default server replaces the fallback resolver for
	// unmatched domains (xray: the JSON is the whole DNS config),
	// still gated so its failure degrades to the old chain.
	effectiveFallback := fallback
	if parsed.defaultAddress != "" {
		factory, err := panelResolverFactory(parsed.defaultAddress, parsed.defaultPort)
		if err != nil {
			logger.Warn("panel DNS: default server unusable, keeping existing resolver",
				zap.Error(err))
		} else {
			effectiveFallback = factory(&dnsGate{
				real: base, fallback: fallback,
				logger: logger, desc: parsed.defaultAddress,
			})
		}
	}

	out := &panelDNSOutbound{
		hosts:    parsed.hosts,
		fallback: effectiveFallback,
		real:     base,
		logger:   logger,
	}
	for _, r := range parsed.rules {
		factory, err := panelResolverFactory(r.address, r.port)
		if err != nil {
			logger.Warn("panel DNS: skipping rule", zap.Error(err))
			continue
		}
		out.rules = append(out.rules, panelDNSRule{
			matchers: r.matchers,
			resolver: factory(&dnsGate{
				real: base, fallback: effectiveFallback,
				logger: logger, desc: r.address,
			}),
			desc: r.address,
		})
	}
	if len(out.rules) == 0 && len(out.hosts) == 0 && effectiveFallback == fallback {
		logger.Warn("panel DNS: no usable DNS rules, keeping default resolver")
		return fallback
	}
	logger.Info("panel DNS routes applied on hysteria2 core",
		zap.Int("rules", len(out.rules)),
		zap.Int("hosts", len(out.hosts)),
		zap.Bool("defaultServer", parsed.defaultAddress != ""))
	return out
}
