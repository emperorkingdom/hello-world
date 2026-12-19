package panel

import (
	"crypto/sha256"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"encoding/json"

	log "github.com/sirupsen/logrus"
)

// Security type
const (
	None    = 0
	Tls     = 1
	Reality = 2
)

type NodeInfo struct {
	Id           int
	Type         string
	Security     int
	PushInterval time.Duration
	PullInterval time.Duration
	RawDNS       RawDNS
	Rules        Rules

	// origin
	VAllss      *VAllssNode
	Shadowsocks *ShadowsocksNode
	Trojan      *TrojanNode
	Tuic        *TuicNode
	AnyTls      *AnyTlsNode
	Hysteria    *HysteriaNode
	Hysteria2   *Hysteria2Node
	Common      *CommonNode
}

type CommonNode struct {
	Host       string      `json:"host"`
	ServerPort int         `json:"server_port"`
	ServerName string      `json:"server_name"`
	Routes     []Route     `json:"routes"`
	BaseConfig *BaseConfig `json:"base_config"`
}

type Route struct {
	Id          int         `json:"id"`
	Match       interface{} `json:"match"`
	Action      string      `json:"action"`
	ActionValue string      `json:"action_value"`
}
type BaseConfig struct {
	PushInterval any `json:"push_interval"`
	PullInterval any `json:"pull_interval"`
}

// VAllssNode is vmess and vless node info
type VAllssNode struct {
	CommonNode
	Tls                 int             `json:"tls"`
	TlsSettings         TlsSettings     `json:"tls_settings"`
	TlsSettingsBack     *TlsSettings    `json:"tlsSettings"`
	Network             string          `json:"network"`
	NetworkSettings     json.RawMessage `json:"network_settings"`
	NetworkSettingsBack json.RawMessage `json:"networkSettings"`
	Encryption          string          `json:"encryption"`
	EncryptionSettings  EncSettings     `json:"encryption_settings"`
	ServerName          string          `json:"server_name"`

	// vless only
	Flow          string        `json:"flow"`
	RealityConfig RealityConfig `json:"-"`
}

type TlsSettings struct {
	ServerName  string `json:"server_name"`
	Dest        string `json:"dest"`
	ServerPort  string `json:"server_port"`
	ShortId     string `json:"short_id"`
	PrivateKey  string `json:"private_key"`
	Mldsa65Seed string `json:"mldsa65Seed"`
	Xver        uint64 `json:"xver,string"`
}

type EncSettings struct {
	Mode          string `json:"mode"`
	Ticket        string `json:"ticket"`
	ServerPadding string `json:"server_padding"`
	PrivateKey    string `json:"private_key"`
}

type RealityConfig struct {
	Xver         uint64 `json:"Xver"`
	MinClientVer string `json:"MinClientVer"`
	MaxClientVer string `json:"MaxClientVer"`
	MaxTimeDiff  string `json:"MaxTimeDiff"`
}

type ShadowsocksNode struct {
	CommonNode
	Cipher    string `json:"cipher"`
	ServerKey string `json:"server_key"`
}

type TrojanNode struct {
	CommonNode
	Network         string          `json:"network"`
	NetworkSettings json.RawMessage `json:"networkSettings"`
}

type TuicNode struct {
	CommonNode
	CongestionControl string `json:"congestion_control"`
	ZeroRTTHandshake  bool   `json:"zero_rtt_handshake"`
}

type AnyTlsNode struct {
	CommonNode
	PaddingScheme []string `json:"padding_scheme,omitempty"`
}

type HysteriaNode struct {
	CommonNode
	UpMbps   int    `json:"up_mbps"`
	DownMbps int    `json:"down_mbps"`
	Obfs     string `json:"obfs"`
}

type Hysteria2Node struct {
	CommonNode
	Ignore_Client_Bandwidth bool   `json:"ignore_client_bandwidth"`
	UpMbps                  int    `json:"up_mbps"`
	DownMbps                int    `json:"down_mbps"`
	ObfsType                string `json:"obfs"`
	ObfsPassword            string `json:"obfs-password"`
}

type RawDNS struct {
	DNSMap  map[string]map[string]interface{}
	DNSJson []byte
}

type Rules struct {
	Regexp   []string
	Protocol []string
}

// Bounds on panel-supplied collections. The 32MB response-body cap
// alone does not bound expansion: one route whose match string is
// "a,a,a,..." splits into ~16M strings (~400MB) before the
// limiter's own rule cap ever runs. Reject the whole node update
// instead (the old node keeps running) rather than truncating
// audit rules silently.
const (
	maxAuditRules    = 10000 // matches limiter's cap
	maxDNSDomains    = 10000
	maxDNSJsonBytes  = 1 << 20
	maxPaddingScheme = 1024
	maxNetworkSetLen = 1 << 20
	// Total route entries: audit+DNS caps bound the useful ones,
	// but an unbounded routes array (32MB body ≈ 1M minimal
	// entries) still cost a full scan and, for unknown actions,
	// one warning log line per entry on every node reload.
	maxRoutes         = 20000
	maxActionValueLen = 4096
)

// MaxMbps bounds panel bandwidth values: cores multiply Mbps by
// ~1e6 into uint64 byte rates, so an absurd panel value (or a
// negative one cast to uint64) would wrap. 1e6 Mbps = 1 Tbps.
const MaxMbps = 1000000

func ClampMbps(mbps int) int {
	switch {
	case mbps < 0:
		return 0
	case mbps > MaxMbps:
		return MaxMbps
	default:
		return mbps
	}
}

func (c *Client) GetNodeInfo() (node *NodeInfo, err error) {
	const path = "/api/v1/server/UniProxy/config"
	req := c.client.R().ForceContentType("application/json")
	if etag := c.getNodeEtag(); etag != "" {
		// An empty If-None-Match header is not the same as no
		// header for some panels/CDNs; only send a real etag.
		req.SetHeader("If-None-Match", etag)
	}
	r, err := req.Get(path)

	if r == nil {
		return nil, fmt.Errorf("received nil response")
	}
	if err == nil && r.StatusCode() == 304 {
		return nil, nil
	}
	if err = c.checkResponse(r, path, err); err != nil {
		return nil, err
	}
	newBodyHash := sha256.Sum256(r.Body())
	newEtag := r.Header().Get("ETag")
	c.etagMu.Lock()
	sameBody := c.responseBodyHash == newBodyHash
	if sameBody {
		// Body unchanged but the panel rotated its etag (e.g. a
		// timestamp-based etag): adopt the new etag or every later
		// poll re-downloads the full config forever, since the
		// stale If-None-Match never matches again.
		c.nodeEtag = newEtag
	}
	c.etagMu.Unlock()
	if sameBody {
		return nil, nil
	}
	// Do not commit etag/hash yet: if parsing below fails, the next
	// poll must fetch the same change again instead of seeing 304 /
	// same hash and losing the node update forever.
	node = &NodeInfo{
		Id:   c.NodeId,
		Type: c.NodeType,
		RawDNS: RawDNS{
			DNSMap:  make(map[string]map[string]interface{}),
			DNSJson: []byte(""),
		},
	}
	// parse protocol params
	var cm *CommonNode
	switch c.NodeType {
	case "vmess", "vless":
		rsp := &VAllssNode{}
		err = json.Unmarshal(r.Body(), rsp)
		if err != nil {
			return nil, fmt.Errorf("decode v2ray params error: %s", err)
		}
		if len(rsp.NetworkSettingsBack) > 0 {
			rsp.NetworkSettings = rsp.NetworkSettingsBack
			rsp.NetworkSettingsBack = nil
		}
		if rsp.TlsSettingsBack != nil {
			rsp.TlsSettings = *rsp.TlsSettingsBack
			rsp.TlsSettingsBack = nil
		}
		cm = &rsp.CommonNode
		node.VAllss = rsp
		node.Security = node.VAllss.Tls
	case "shadowsocks":
		rsp := &ShadowsocksNode{}
		err = json.Unmarshal(r.Body(), rsp)
		if err != nil {
			return nil, fmt.Errorf("decode shadowsocks params error: %s", err)
		}
		cm = &rsp.CommonNode
		node.Shadowsocks = rsp
		node.Security = None
	case "trojan":
		rsp := &TrojanNode{}
		err = json.Unmarshal(r.Body(), rsp)
		if err != nil {
			return nil, fmt.Errorf("decode trojan params error: %s", err)
		}
		cm = &rsp.CommonNode
		node.Trojan = rsp
		node.Security = Tls
	case "tuic":
		rsp := &TuicNode{}
		err = json.Unmarshal(r.Body(), rsp)
		if err != nil {
			return nil, fmt.Errorf("decode tuic params error: %s", err)
		}
		cm = &rsp.CommonNode
		node.Tuic = rsp
		node.Security = Tls
	case "anytls":
		rsp := &AnyTlsNode{}
		err = json.Unmarshal(r.Body(), rsp)
		if err != nil {
			return nil, fmt.Errorf("decode anytls params error: %s", err)
		}
		cm = &rsp.CommonNode
		node.AnyTls = rsp
		node.Security = Tls
	case "hysteria":
		rsp := &HysteriaNode{}
		err = json.Unmarshal(r.Body(), rsp)
		if err != nil {
			return nil, fmt.Errorf("decode hysteria params error: %s", err)
		}
		cm = &rsp.CommonNode
		node.Hysteria = rsp
		node.Security = Tls
	case "hysteria2":
		rsp := &Hysteria2Node{}
		err = json.Unmarshal(r.Body(), rsp)
		if err != nil {
			return nil, fmt.Errorf("decode hysteria2 params error: %s", err)
		}
		cm = &rsp.CommonNode
		node.Hysteria2 = rsp
		node.Security = Tls
	}

	if cm == nil {
		return nil, fmt.Errorf("decode node params error: empty response")
	}
	// Reject an unknown security mode: cores switch on
	// None/Tls/Reality and treat anything else as plaintext, so a
	// garbage tls value from the panel (e.g. 3) silently downgraded
	// a TLS/Reality node to cleartext instead of failing the sync
	// and keeping the old node running.
	switch node.Security {
	case None, Tls, Reality:
	default:
		return nil, fmt.Errorf("invalid tls/security value %d from panel", node.Security)
	}
	if len(cm.Routes) > maxRoutes {
		return nil, fmt.Errorf("too many routes: %d (max %d)", len(cm.Routes), maxRoutes)
	}
	// Reject an out-of-range port here: cores cast ServerPort to
	// uint16/uint32, so e.g. 70000 would silently listen on 4464
	// and a negative value would wrap to a huge port.
	if cm.ServerPort < 1 || cm.ServerPort > 65535 {
		return nil, fmt.Errorf("invalid server_port %d from panel", cm.ServerPort)
	}
	// Normalize per-protocol scalars/collections the cores cast or
	// iterate without bounds of their own.
	if node.Hysteria != nil {
		node.Hysteria.UpMbps = ClampMbps(node.Hysteria.UpMbps)
		node.Hysteria.DownMbps = ClampMbps(node.Hysteria.DownMbps)
	}
	if node.Hysteria2 != nil {
		node.Hysteria2.UpMbps = ClampMbps(node.Hysteria2.UpMbps)
		node.Hysteria2.DownMbps = ClampMbps(node.Hysteria2.DownMbps)
	}
	if node.AnyTls != nil && len(node.AnyTls.PaddingScheme) > maxPaddingScheme {
		return nil, fmt.Errorf("padding_scheme too large: %d entries", len(node.AnyTls.PaddingScheme))
	}
	if node.VAllss != nil && len(node.VAllss.NetworkSettings) > maxNetworkSetLen {
		return nil, fmt.Errorf("network_settings too large: %d bytes", len(node.VAllss.NetworkSettings))
	}
	if node.Trojan != nil && len(node.Trojan.NetworkSettings) > maxNetworkSetLen {
		return nil, fmt.Errorf("network_settings too large: %d bytes", len(node.Trojan.NetworkSettings))
	}
	// parse rules and dns
	dnsDomains := 0
	unknownActions := map[string]int{}
	for i := range cm.Routes {
		if len(cm.Routes[i].ActionValue) > maxActionValueLen {
			return nil, fmt.Errorf("route action_value too long: %d bytes", len(cm.Routes[i].ActionValue))
		}
		var matchs []string
		switch m := cm.Routes[i].Match.(type) {
		case string:
			// Count before splitting: Split on a multi-MB
			// comma string allocates the full slice first.
			if strings.Count(m, ",")+1 > maxAuditRules+maxDNSDomains {
				return nil, fmt.Errorf("route match list too large")
			}
			matchs = strings.Split(m, ",")
		case []string:
			matchs = m
		case []interface{}:
			if len(m) > maxAuditRules+maxDNSDomains {
				return nil, fmt.Errorf("route match list too large: %d", len(m))
			}
			for _, v := range m {
				if s, ok := v.(string); ok {
					matchs = append(matchs, s)
				}
			}
		default:
			continue
		}
		if len(matchs) == 0 {
			continue
		}
		switch cm.Routes[i].Action {
		case "block":
			for _, v := range matchs {
				if strings.HasPrefix(v, "protocol:") {
					if len(node.Rules.Protocol) >= maxAuditRules {
						return nil, fmt.Errorf("too many protocol audit rules (max %d)", maxAuditRules)
					}
					node.Rules.Protocol = append(node.Rules.Protocol, strings.TrimPrefix(v, "protocol:"))
				} else {
					if len(node.Rules.Regexp) >= maxAuditRules {
						return nil, fmt.Errorf("too many domain audit rules (max %d)", maxAuditRules)
					}
					node.Rules.Regexp = append(node.Rules.Regexp, strings.TrimPrefix(v, "regexp:"))
				}
			}
		case "dns":
			if matchs[0] != "main" {
				dnsDomains += len(matchs)
				if dnsDomains > maxDNSDomains {
					return nil, fmt.Errorf("too many dns route domains (max %d)", maxDNSDomains)
				}
				domains := append([]string(nil), matchs...)
				node.RawDNS.DNSMap[strconv.Itoa(i)] = map[string]interface{}{
					"address": cm.Routes[i].ActionValue,
					"domains": domains,
				}
			} else {
				total := 0
				for _, s := range matchs[1:] {
					total += len(s)
					if total > maxDNSJsonBytes {
						return nil, fmt.Errorf("dns route json too large (max %d bytes)", maxDNSJsonBytes)
					}
				}
				node.RawDNS.DNSJson = []byte(strings.Join(matchs[1:], ""))
			}
		default:
			// Aggregate: one warning per distinct action, not one
			// per route entry (a panel sending thousands of
			// unsupported routes flooded the log on every reload).
			unknownActions[cm.Routes[i].Action]++
		}
	}
	for action, n := range unknownActions {
		log.Warnf("panel route action %q not supported, ignored (%d routes)", action, n)
	}

	// set interval
	if cm.BaseConfig != nil {
		node.PushInterval = intervalToTime(cm.BaseConfig.PushInterval)
		node.PullInterval = intervalToTime(cm.BaseConfig.PullInterval)
	}
	node.PushInterval = NormalizePanelInterval(node.PushInterval)
	node.PullInterval = NormalizePanelInterval(node.PullInterval)

	node.Common = cm
	// clear
	cm.Routes = nil
	cm.BaseConfig = nil

	// Parse succeeded: now it is safe to remember etag/hash.
	c.etagMu.Lock()
	c.responseBodyHash = newBodyHash
	c.nodeEtag = newEtag
	c.etagMu.Unlock()
	return node, nil
}

// Panel pull/push interval bounds. A zero or tiny interval from the
// panel (misconfiguration or a hostile/buggy panel) would hammer the
// panel and burn CPU in a tight poll/report loop, so anything below
// MinPanelInterval is clamped up; missing/invalid values fall back to
// the historical default of one minute. The upper bound keeps a huge
// value from overflowing time.Duration or effectively disabling
// user sync / traffic reporting forever.
const (
	MinPanelInterval     = 5 * time.Second
	DefaultPanelInterval = time.Minute
	MaxPanelInterval     = 24 * time.Hour
)

// NormalizePanelInterval clamps a panel-supplied pull/push interval
// into [MinPanelInterval, MaxPanelInterval], mapping non-positive
// values to DefaultPanelInterval.
func NormalizePanelInterval(d time.Duration) time.Duration {
	switch {
	case d <= 0:
		return DefaultPanelInterval
	case d < MinPanelInterval:
		return MinPanelInterval
	case d > MaxPanelInterval:
		return MaxPanelInterval
	default:
		return d
	}
}

// intervalToTime converts a panel interval value (seconds, as a JSON
// number or string) to a Duration. Invalid, negative, NaN or
// non-numeric values return 0 (NormalizePanelInterval then applies
// the default); huge values are capped instead of overflowing.
func intervalToTime(i interface{}) time.Duration {
	var seconds float64
	switch v := i.(type) {
	case nil:
		return 0
	case string:
		n, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 0
		}
		seconds = n
	default:
		rv := reflect.ValueOf(i)
		switch rv.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			seconds = float64(rv.Int())
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			seconds = float64(rv.Uint())
		case reflect.Float32, reflect.Float64:
			seconds = rv.Float()
		default:
			return 0
		}
	}
	if seconds != seconds || seconds <= 0 { // NaN or non-positive
		return 0
	}
	if seconds > MaxPanelInterval.Seconds() { // also catches +Inf
		return MaxPanelInterval
	}
	return time.Duration(seconds * float64(time.Second))
}
