package hy2

import (
	"errors"
	"fmt"
	"strings"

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
}

func (h *Hysteria2) AddNode(tag string, info *panel.NodeInfo, config *conf.Options) error {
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
			ReportMinTrafficBytes: config.ReportMinTraffic * 1024,
		},
		Auth: &V2bX{usersMap: make(map[string]int)},
	}
	hyconfig, err := n.getHyConfig(info, config, &c)
	if err != nil {
		return err
	}
	hyconfig.Authenticator = n.Auth
	s, err := server.NewServer(hyconfig)
	if err != nil {
		return err
	}
	n.Hy2server = s
	h.mu.Lock()
	if old, ok := h.Hy2nodes[tag]; ok && old.Hy2server != nil {
		_ = old.Hy2server.Close()
	}
	h.Hy2nodes[tag] = n
	h.mu.Unlock()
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
		return errors.New("the node is not have")
	}
	if n.Hy2server != nil {
		return n.Hy2server.Close()
	}
	return nil
}
