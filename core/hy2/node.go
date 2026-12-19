package hy2

import (
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/apernet/hysteria/core/v2/server"
	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/conf"
	"github.com/spf13/viper"
	"go.uber.org/zap"
)

type Hysteria2node struct {
	Hy2server     server.Server
	Tag           string
	Logger        *zap.Logger
	EventLogger   server.EventLogger
	TrafficLogger server.TrafficLogger
	Auth          *V2bX

	// masqServers are the optional TCP masquerade HTTP/HTTPS
	// servers; they must be stopped when the node is deleted or
	// their listen ports leak.
	masqMu      sync.Mutex
	masqServers []*http.Server
}

// close stops the QUIC server and the TCP masquerade servers.
func (n *Hysteria2node) close() error {
	n.stopMasqTCPServers()
	if n.Hy2server != nil {
		return n.Hy2server.Close()
	}
	return nil
}

func (h *Hysteria2) AddNode(tag string, info *panel.NodeInfo, config *conf.Options) error {
	// Illegal core combination (single hysteria2 core with e.g. a
	// vless node, bypassing the selector's protocol check):
	// getHyConfig dereferences info.Hysteria2 and panicked after
	// binding the UDP port. Reject before touching anything.
	if info == nil || info.Type != "hysteria2" || info.Hysteria2 == nil || info.Common == nil {
		typ := "<nil>"
		if info != nil {
			typ = info.Type
		}
		return fmt.Errorf("hysteria2 core does not support node type %q", typ)
	}
	if config.SendIP != "" {
		// SendIP only pins the xray freedom outbound; the hy2
		// direct outbound has no source-IP wiring. Warn instead
		// of letting the operator believe egress is pinned.
		h.Logger.Warn("SendIP ignored on hysteria2 core", zap.String("tag", tag))
	}
	// Panel DNS routes are applied in getOutboundConfig (dns.go);
	// unusable entries degrade to the default resolver with warnings
	// there, never failing the node.
	var c serverConfig
	v := viper.New()
	if len(config.Hysteria2ConfigPath) != 0 {
		v.SetConfigFile(config.Hysteria2ConfigPath)
		if err := v.ReadInConfig(); err != nil {
			return fmt.Errorf("failed to read server config: %w", err)
		}
		if err := v.Unmarshal(&c); err != nil {
			return fmt.Errorf("failed to parse server config: %w", err)
		}
	}
	auth := &V2bX{Tag: tag, usersMap: make(map[string]int)}
	n := &Hysteria2node{
		Tag:    tag,
		Logger: h.Logger,
		EventLogger: &serverLogger{
			Tag:    tag,
			logger: h.Logger,
		},
		TrafficLogger: &HookServer{
			Tag:                   tag,
			logger:                h.Logger,
			auth:                  auth,
			ReportMinTrafficBytes: config.ReportMinTraffic * 1024,
		},
		Auth: auth,
	}
	hyconfig, err := n.getHyConfig(info, config, &c)
	if err != nil {
		return err
	}
	hyconfig.Authenticator = n.Auth
	s, err := server.NewServer(hyconfig)
	if err != nil {
		// getHyConfig already bound the UDP port and may have
		// started masquerade TCP servers; release both so a
		// retry can bind again.
		n.stopMasqTCPServers()
		if hyconfig.Conn != nil {
			_ = hyconfig.Conn.Close()
		}
		return err
	}
	n.Hy2server = s
	h.mu.Lock()
	old := h.Hy2nodes[tag]
	h.Hy2nodes[tag] = n
	h.mu.Unlock()
	if old != nil {
		// Close outside h.mu: masquerade shutdown can take
		// seconds, and holding the lock blocked getNode for
		// AddUsers/traffic of every hy2 node meanwhile.
		_ = old.close()
	}
	go func() {
		if err := s.Serve(); err != nil {
			if !strings.Contains(err.Error(), "quic: server closed") {
				h.Logger.Error("Server Error", zap.Error(err))
			}
		}
	}()
	return nil
}

func (h *Hysteria2) DelNode(tag string) error {
	h.mu.Lock()
	n, ok := h.Hy2nodes[tag]
	if ok {
		delete(h.Hy2nodes, tag)
	}
	h.mu.Unlock()
	if !ok {
		// Idempotent like sing/xray: a reload retry after a
		// partially completed delete must not get stuck.
		return nil
	}
	return n.close()
}
