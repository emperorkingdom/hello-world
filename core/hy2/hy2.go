package hy2

import (
	"sync"

	"github.com/emperorkingdom/hello-world/conf"
	vCore "github.com/emperorkingdom/hello-world/core"
	"go.uber.org/zap"
)

var _ vCore.Core = (*Hysteria2)(nil)

type Hysteria2 struct {
	// mu guards Hy2nodes; each node has its own Authenticator so a
	// user added on one node cannot authenticate on another.
	mu       sync.RWMutex
	Hy2nodes map[string]*Hysteria2node
	Logger   *zap.Logger
}

func (h *Hysteria2) getNode(tag string) (*Hysteria2node, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	n, ok := h.Hy2nodes[tag]
	return n, ok
}

func init() {
	vCore.RegisterCore("hysteria2", New)
}

func New(c *conf.CoreConfig) (vCore.Core, error) {
	if c.Hysteria2Config == nil {
		c.Hysteria2Config = conf.NewHysteria2Config()
	}
	loglever := "error"
	if c.Hysteria2Config.LogConfig.Level != "" {
		loglever = c.Hysteria2Config.LogConfig.Level
	}
	log, err := initLogger(loglever, "console")
	if err != nil {
		return nil, err
	}
	return &Hysteria2{
		Hy2nodes: make(map[string]*Hysteria2node),
		Logger:   log,
	}, nil
}

func (h *Hysteria2) Protocols() []string {
	return []string{"hysteria2"}
}

func (h *Hysteria2) Start() error { return nil }

func (h *Hysteria2) Close() error {
	h.mu.Lock()
	nodes := h.Hy2nodes
	h.Hy2nodes = make(map[string]*Hysteria2node)
	h.mu.Unlock()
	var firstErr error
	for _, n := range nodes {
		if err := n.close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (h *Hysteria2) Type() string { return "hysteria2" }
