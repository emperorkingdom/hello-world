package conf

import (
	"encoding/json"
	"fmt"
	"strings"
)

type CoreConfig struct {
	Type            string           `json:"Type"`
	Name            string           `json:"Name"`
	XrayConfig      *XrayConfig      `json:"-"`
	SingConfig      *SingConfig      `json:"-"`
	Hysteria2Config *Hysteria2Config `json:"-"`
}

type _CoreConfig CoreConfig

func (c *CoreConfig) UnmarshalJSON(b []byte) error {
	err := json.Unmarshal(b, (*_CoreConfig)(c))
	if err != nil {
		return err
	}
	// Normalize case: "Sing"/"Xray" previously left the per-core
	// config nil (selector lowercases for lookup) and panicked in
	// the core constructor.
	c.Type = strings.ToLower(strings.TrimSpace(c.Type))
	c.Name = strings.TrimSpace(c.Name)
	switch c.Type {
	case "xray":
		c.XrayConfig = NewXrayConfig()
		return json.Unmarshal(b, c.XrayConfig)
	case "sing":
		c.SingConfig = NewSingConfig()
		return json.Unmarshal(b, c.SingConfig)
	case "hysteria2":
		c.Hysteria2Config = NewHysteria2Config()
		return json.Unmarshal(b, c.Hysteria2Config)
	default:
		// Fail at config load with the offending value, like
		// Options.Core; previously this left all per-core configs
		// nil and surfaced later as a bare "unknown core type".
		return fmt.Errorf("unsupported core Type %q: must be xray, sing or hysteria2", c.Type)
	}
}
