package conf

import (
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"

	"encoding/json"
)

type NodeConfig struct {
	ApiConfig ApiConfig `json:"-"`
	Options   Options   `json:"-"`
}

type rawNodeConfig struct {
	Include string          `json:"Include"`
	ApiRaw  json.RawMessage `json:"ApiConfig"`
	OptRaw  json.RawMessage `json:"Options"`
}

type ApiConfig struct {
	APIHost      string `json:"ApiHost"`
	APISendIP    string `json:"ApiSendIP"`
	NodeID       int    `json:"NodeID"`
	Key          string `json:"ApiKey"`
	NodeType     string `json:"NodeType"`
	Timeout      int    `json:"Timeout"`
	RuleListPath string `json:"RuleListPath"`
}

func (n *NodeConfig) UnmarshalJSON(data []byte) (err error) {
	rn := rawNodeConfig{}
	err = json.Unmarshal(data, &rn)
	if err != nil {
		return err
	}
	if len(rn.Include) != 0 {
		if strings.HasPrefix(rn.Include, "http://") || strings.HasPrefix(rn.Include, "https://") {
			client := &http.Client{Timeout: 30 * time.Second}
			rsp, err := client.Get(rn.Include)
			if err != nil {
				return err
			}
			defer rsp.Body.Close()
			if rsp.StatusCode < 200 || rsp.StatusCode >= 300 {
				return fmt.Errorf("open include file error: http status %d", rsp.StatusCode)
			}
			data, err = readConfigBytes(rsp.Body)
			if err != nil {
				return fmt.Errorf("open include file error: %s", err)
			}
		} else {
			f, err := os.Open(rn.Include)
			if err != nil {
				return fmt.Errorf("open include file error: %s", err)
			}
			defer f.Close()
			data, err = readConfigBytes(f)
			if err != nil {
				return fmt.Errorf("open include file error: %s", err)
			}
		}
		// A nested Include was silently ignored (only one level is
		// resolved), leaving a half-empty node config that failed
		// later with unrelated panel errors. Reject it explicitly.
		var probe rawNodeConfig
		if err = json.Unmarshal(data, &probe); err != nil {
			return fmt.Errorf("unmarshal include file error: %s", err)
		}
		if len(probe.Include) != 0 {
			return fmt.Errorf("nested Include %q is not supported", probe.Include)
		}
		err = json.Unmarshal(data, &rn)
		if err != nil {
			return fmt.Errorf("unmarshal include file error: %s", err)
		}
	}

	n.ApiConfig = ApiConfig{
		APIHost: "http://127.0.0.1",
		Timeout: 10,
	}
	if len(rn.ApiRaw) > 0 {
		err = json.Unmarshal(rn.ApiRaw, &n.ApiConfig)
		if err != nil {
			return
		}
	} else {
		err = json.Unmarshal(data, &n.ApiConfig)
		if err != nil {
			return
		}
	}

	n.Options = Options{
		ListenIP:   "0.0.0.0",
		SendIP:     "0.0.0.0",
		CertConfig: NewCertConfig(),
	}
	if len(rn.OptRaw) > 0 {
		err = json.Unmarshal(rn.OptRaw, &n.Options)
		if err != nil {
			return
		}
	} else {
		err = json.Unmarshal(data, &n.Options)
		if err != nil {
			return
		}
	}
	return
}

// clampTrafficThreshold bounds a KB traffic threshold so the byte
// conversions downstream (x1024 / x1000) cannot overflow int64.
func clampTrafficThreshold(v int64) int64 {
	switch {
	case v < 0:
		return 0
	case v > 1<<40:
		return 1 << 40
	default:
		return v
	}
}

// clampLimit bounds a Mbps/device/connection limit to
// [0, 1e6]; 0 means unlimited, matching panel.ClampMbps.
func clampLimit(v int) int {
	switch {
	case v < 0:
		return 0
	case v > 1000000:
		return 1000000
	default:
		return v
	}
}

type Options struct {
	Name                   string          `json:"Name"`
	Core                   string          `json:"Core"`
	CoreName               string          `json:"CoreName"`
	ListenIP               string          `json:"ListenIP"`
	SendIP                 string          `json:"SendIP"`
	DeviceOnlineMinTraffic int64           `json:"DeviceOnlineMinTraffic"`
	ReportMinTraffic       int64           `json:"ReportMinTraffic"`
	TrafficStateDir        string          `json:"TrafficStateDir,omitempty"`
	LimitConfig            LimitConfig     `json:"LimitConfig"`
	RawOptions             json.RawMessage `json:"RawOptions"`
	XrayOptions            *XrayOptions    `json:"XrayOptions"`
	SingOptions            *SingOptions    `json:"SingOptions"`
	Hysteria2ConfigPath    string          `json:"Hysteria2ConfigPath"`
	CertConfig             *CertConfig     `json:"CertConfig"`
}

func (o *Options) UnmarshalJSON(data []byte) error {
	type opt Options
	err := json.Unmarshal(data, (*opt)(o))
	if err != nil {
		return err
	}
	// Older installers wrote MinReportTraffic. An explicit canonical
	// value, including zero, takes precedence over that legacy spelling.
	var thresholds struct {
		Canonical *int64 `json:"ReportMinTraffic"`
		Legacy    *int64 `json:"MinReportTraffic"`
	}
	if err := json.Unmarshal(data, &thresholds); err != nil {
		return err
	}
	if thresholds.Canonical == nil && thresholds.Legacy != nil {
		o.ReportMinTraffic = *thresholds.Legacy
	}
	if o.CertConfig != nil {
		o.CertConfig.CertMode = strings.ToLower(strings.TrimSpace(o.CertConfig.CertMode))
	}
	// Clamp traffic thresholds: negative values made every user
	// (even zero-traffic) report every cycle, and huge values
	// overflowed the *1024 / *1000 byte conversions downstream
	// into negative thresholds with the same effect.
	o.ReportMinTraffic = clampTrafficThreshold(o.ReportMinTraffic)
	o.DeviceOnlineMinTraffic = clampTrafficThreshold(o.DeviceOnlineMinTraffic)
	// Clamp limit values: a huge SpeedLimit overflowed the
	// limiter's Mbps->bytes multiplication into a negative rate
	// (silently unlimited), and negative limits meant "unlimited"
	// only by accident of the comparisons downstream.
	o.LimitConfig.SpeedLimit = clampLimit(o.LimitConfig.SpeedLimit)
	o.LimitConfig.IPLimit = clampLimit(o.LimitConfig.IPLimit)
	o.LimitConfig.ConnLimit = clampLimit(o.LimitConfig.ConnLimit)
	if d := o.LimitConfig.DynamicSpeedLimitConfig; d != nil {
		d.SpeedLimit = clampLimit(d.SpeedLimit)
	}
	o.Name = strings.TrimSpace(o.Name)
	o.CoreName = strings.TrimSpace(o.CoreName)
	if err := o.normalizeIPs(); err != nil {
		return err
	}
	o.Core = strings.ToLower(strings.TrimSpace(o.Core))
	switch o.Core {
	case "xray":
		o.RawOptions = data
		o.XrayOptions = nil
		return o.EnsureCoreOptions("xray")
	case "sing":
		o.RawOptions = data
		o.SingOptions = nil
		return o.EnsureCoreOptions("sing")
	case "hysteria2":
		o.RawOptions = data
		return nil
	case "":
		o.RawOptions = data
	default:
		// A typo'd Core previously fell back to the selector's
		// priority core silently, running the node on the wrong
		// kernel. Fail loudly at config load instead.
		return fmt.Errorf("unsupported Core %q: must be xray, sing or hysteria2", o.Core)
	}
	return nil
}

// stripIPBrackets removes the [] around an IPv6 literal copied from
// a URL/host:port ("[::1]"). The three cores disagreed on it: xray
// stripped it, sing rejected it, hy2 built "[[::1]]:port" and failed.
func stripIPBrackets(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '[' && s[len(s)-1] == ']' {
		return strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

// normalizeIPs validates ListenIP/SendIP at config load. This is a
// safety fix, not just tidiness: xray's ParseAddress turns anything
// that is not an IP literal into a *domain* address whose IP() is
// nil, so a typo'd ListenIP ("127.0.0.01", "localhost") silently
// listened on ALL interfaces instead of the intended one, while
// sing rejected it and hy2 resolved it. All cores now see the same
// canonical IP literal or a clear config error.
//
// An empty ListenIP means the historical default wildcard. An
// unspecified SendIP (0.0.0.0 / ::, including the built-in default)
// is normalized to "" (unset): as an xray sendThrough it is not a
// real source address, but its address family still restricted
// xray's DNS lookup to A-only (0.0.0.0) or AAAA-only (::), breaking
// IPv6-only / IPv4-only destinations when EnableDNS was on. The
// xray sendThrough keywords "origin"/"srcip" are preserved.
func (o *Options) normalizeIPs() error {
	o.ListenIP = stripIPBrackets(o.ListenIP)
	if o.ListenIP == "" {
		o.ListenIP = "0.0.0.0"
	}
	addr, err := netip.ParseAddr(o.ListenIP)
	if err != nil {
		return fmt.Errorf("invalid ListenIP %q: must be an IP address (e.g. 0.0.0.0, ::, 127.0.0.1)", o.ListenIP)
	}
	if addr.Zone() != "" {
		// xray cannot express a zone and would fall back to a
		// wildcard listen; reject instead of silently widening.
		return fmt.Errorf("invalid ListenIP %q: IPv6 zone is not supported by all cores", o.ListenIP)
	}
	o.ListenIP = addr.String()

	o.SendIP = stripIPBrackets(o.SendIP)
	if o.SendIP == "" || o.SendIP == "origin" || o.SendIP == "srcip" {
		return nil
	}
	addr, err = netip.ParseAddr(o.SendIP)
	if err != nil {
		return fmt.Errorf("invalid SendIP %q: must be an IP address", o.SendIP)
	}
	if addr.Zone() != "" {
		return fmt.Errorf("invalid SendIP %q: IPv6 zone is not supported by all cores", o.SendIP)
	}
	if addr.IsUnspecified() {
		o.SendIP = ""
		return nil
	}
	o.SendIP = addr.String()
	return nil
}

// EnsureCoreOptions parses the flat per-core option fields
// (EnableDNS, EnableTFO, MultiplexConfig, ...) from RawOptions for
// the core that will actually run the node. Previously they were
// only parsed when the operator also wrote "Core" explicitly: with
// Core omitted (the common case) the selector re-unmarshalled
// RawOptions into Options, which still had Core=="" and parsed
// nothing, and a single-core setup never parsed them at all — so
// e.g. EnableDNS/EnableProxyProtocol in the config were silently
// ignored. A nested "XrayOptions"/"SingOptions" object, if present,
// is applied after the flat fields and wins. Idempotent: an
// already-parsed options struct is left alone.
func (o *Options) EnsureCoreOptions(coreType string) error {
	switch coreType {
	case "xray":
		if o.XrayOptions != nil {
			return nil
		}
		opts := NewXrayOptions()
		if err := parseCoreOptionFields(o.RawOptions, "XrayOptions", opts); err != nil {
			return err
		}
		o.XrayOptions = opts
	case "sing":
		if o.SingOptions != nil {
			clampSingOptions(o.SingOptions)
			return nil
		}
		opts := NewSingOptions()
		if err := parseCoreOptionFields(o.RawOptions, "SingOptions", opts); err != nil {
			return err
		}
		clampSingOptions(opts)
		o.SingOptions = opts
	}
	return nil
}

func parseCoreOptionFields(raw json.RawMessage, nestedKey string, opts any) error {
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, opts); err != nil {
		return err
	}
	var nested map[string]json.RawMessage
	if err := json.Unmarshal(raw, &nested); err != nil {
		return err
	}
	if v, ok := nested[nestedKey]; ok && len(v) > 0 && string(v) != "null" {
		if err := json.Unmarshal(v, opts); err != nil {
			return fmt.Errorf("unmarshal %s error: %w", nestedKey, err)
		}
	}
	return nil
}

// clampSingOptions bounds sing multiplex Brutal rates like every
// other Mbps value: a negative/huge value cast to uint64 in
// sing-box wrapped into an absurd bandwidth.
func clampSingOptions(o *SingOptions) {
	if o == nil || o.Multiplex == nil {
		return
	}
	o.Multiplex.Brutal.UpMbps = clampLimit(o.Multiplex.Brutal.UpMbps)
	o.Multiplex.Brutal.DownMbps = clampLimit(o.Multiplex.Brutal.DownMbps)
}
