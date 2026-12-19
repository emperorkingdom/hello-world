package conf

import (
	"fmt"
	"io"
	"os"

	"github.com/emperorkingdom/hello-world/common/json5"

	"encoding/json/v2"
)

type Conf struct {
	LogConfig   LogConfig    `json:"Log"`
	CoresConfig []CoreConfig `json:"Cores"`
	NodeConfig  []NodeConfig `json:"Nodes"`
}

func New() *Conf {
	return &Conf{
		LogConfig: LogConfig{
			Level:  "info",
			Output: "",
		},
	}
}

// maxConfigBytes caps the config (and Include) file size. Reading
// limit+1 lets an oversized file produce a clear error instead of
// a truncated-JSON unmarshal failure.
const maxConfigBytes = 10 << 20

func readConfigBytes(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(json5.NewTrimNodeReader(r), maxConfigBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxConfigBytes {
		return nil, fmt.Errorf("config file too large (max %d bytes)", maxConfigBytes)
	}
	return data, nil
}

func (p *Conf) LoadFromPath(filePath string) error {
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("open config file error: %s", err)
	}
	defer f.Close()

	data, err := readConfigBytes(f)
	if err != nil {
		return fmt.Errorf("read config file error: %s", err)
	}

	err = json.Unmarshal(data, p)
	if err != nil {
		return fmt.Errorf("unmarshal config error: %s", err)
	}
	// An empty Cores/Nodes list is never a working server: it used
	// to start, log "Nodes started" and idle forever serving
	// nothing (the usual cause is a typo'd top-level key, which
	// JSON decoding silently ignores). Fail loudly instead; on
	// watch-reload the old config is kept.
	if len(p.CoresConfig) == 0 {
		return fmt.Errorf("no cores configured: check the \"Cores\" list in %s", filePath)
	}
	if len(p.NodeConfig) == 0 {
		return fmt.Errorf("no nodes configured: check the \"Nodes\" list in %s", filePath)
	}

	return nil
}
