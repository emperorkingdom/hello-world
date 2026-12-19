package conf

import (
	"fmt"
	"net/http"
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
	o.ListenIP = strings.TrimSpace(o.ListenIP)
	o.SendIP = strings.TrimSpace(o.SendIP)
	o.Core = strings.ToLower(strings.TrimSpace(o.Core))
	switch o.Core {
	case "xray":
		o.XrayOptions = NewXrayOptions()
		return json.Unmarshal(data, o.XrayOptions)
	case "sing":
		o.SingOptions = NewSingOptions()
		return json.Unmarshal(data, o.SingOptions)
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
