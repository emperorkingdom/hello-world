package xray

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/conf"
	"github.com/emperorkingdom/hello-world/core/xray/app/dispatcher"
	xcommon "github.com/xtls/xray-core/common"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/features/inbound"
	"github.com/xtls/xray-core/features/outbound"
)

type DNSConfig struct {
	Servers []interface{} `json:"servers"`
	Tag     string        `json:"tag"`
}

// AddNode is idempotent and rolls back on failure: both handler configs
// are built before anything is registered, an already-registered
// inbound/outbound with this tag is treated as present (retry after a
// partial failure), and if the outbound step fails the inbound added by
// this call is removed again so no half-built node leaks.
func (c *Xray) AddNode(tag string, info *panel.NodeInfo, config *conf.Options) error {
	// Illegal core combination (single xray core with e.g. a tuic
	// node): buildInbound dereferences the per-protocol struct.
	if info == nil || info.Common == nil {
		return fmt.Errorf("xray core: node %q has no common node info", tag)
	}
	switch info.Type {
	case "vmess", "vless":
		if info.VAllss == nil {
			return fmt.Errorf("xray core: %s node %q missing v2ray params", info.Type, tag)
		}
	case "trojan":
		if info.Trojan == nil {
			return fmt.Errorf("xray core: trojan node %q missing params", tag)
		}
	case "shadowsocks":
		if info.Shadowsocks == nil {
			return fmt.Errorf("xray core: shadowsocks node %q missing params", tag)
		}
	default:
		return fmt.Errorf("xray core does not support node type %q (supports: vmess, vless, shadowsocks, trojan)", info.Type)
	}
	// Parse flat per-core options when Core was omitted (single-core
	// setups never went through the selector); options parsed for
	// another core fall back to defaults instead of panicking.
	if err := config.EnsureCoreOptions("xray"); err != nil {
		return fmt.Errorf("unmarshal option error: %s", err)
	}
	inboundConfig, err := buildInbound(config, info, tag)
	if err != nil {
		return fmt.Errorf("build inbound error: %s", err)
	}
	outBoundConfig, err := buildOutbound(config, tag)
	if err != nil {
		return fmt.Errorf("build outbound error: %s", err)
	}
	addedInbound, err := c.addInbound(inboundConfig)
	if err != nil {
		return fmt.Errorf("add inbound error: %s", err)
	}
	if _, err := c.addOutbound(outBoundConfig); err != nil {
		// Roll back: drop a possibly half-registered outbound (its
		// AddHandler may have registered it before Start failed) and
		// the inbound if this call created it. A pre-existing inbound
		// is left alone.
		_ = c.removeOutbound(tag)
		if addedInbound {
			_ = c.removeInbound(tag)
		}
		return fmt.Errorf("add outbound error: %s", err)
	}
	// Register panel DNS only once the node actually exists: a
	// failed AddNode previously left its DNS in the shared
	// registry/file forever (DelNode via the selector is a no-op
	// for a node that never registered). Panel DNS failure must
	// not fail the node; registerNodeDNS degrades to
	// previous/default DNS with an error log.
	registerNodeDNS(tag, info)
	c.users.mapLock.Lock()
	c.nodeReportMinTrafficBytes[tag] = config.ReportMinTraffic * 1024
	c.users.mapLock.Unlock()
	return nil
}

// addInbound registers the handler. It reports whether this call added
// it; an existing tag counts as success with added=false.
func (c *Xray) addInbound(config *core.InboundHandlerConfig) (bool, error) {
	rawHandler, err := core.CreateObject(c.Server, config)
	if err != nil {
		return false, err
	}
	handler, ok := rawHandler.(inbound.Handler)
	if !ok {
		return false, fmt.Errorf("not an InboundHandler: %T", rawHandler)
	}
	if err := c.ihm.AddHandler(context.Background(), handler); err != nil {
		if strings.Contains(err.Error(), "existing tag found") {
			// Our freshly created handler was never registered or
			// started; close it so it does not leak. (On Start
			// failure the manager already unregisters and closes
			// it, so do not close twice there.)
			_ = handler.Close()
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// addOutbound mirrors addInbound.
func (c *Xray) addOutbound(config *core.OutboundHandlerConfig) (bool, error) {
	rawHandler, err := core.CreateObject(c.Server, config)
	if err != nil {
		return false, err
	}
	handler, ok := rawHandler.(outbound.Handler)
	if !ok {
		return false, fmt.Errorf("not an OutboundHandler: %T", rawHandler)
	}
	if err := c.ohm.AddHandler(context.Background(), handler); err != nil {
		_ = handler.Close()
		if strings.Contains(err.Error(), "existing tag found") {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// DelNode is idempotent: a missing inbound/outbound is not an error, so
// retrying a partially completed delete cannot get stuck. Both handlers
// are attempted and local per-node state (uidMap entries, traffic
// counters, link managers, report threshold) is always cleaned up.
func (c *Xray) DelNode(tag string) error {
	if tag == "" {
		return fmt.Errorf("del node error: empty tag")
	}
	unregisterNodeDNS(tag)
	var errs []error
	if err := c.removeInbound(tag); err != nil && !errors.Is(err, xcommon.ErrNoClue) {
		// proxyman's inbound manager returns common.ErrNoClue when
		// the tag is not registered.
		errs = append(errs, fmt.Errorf("remove in error: %w", err))
	}
	if err := c.removeOutbound(tag); err != nil && !errors.Is(err, xcommon.ErrNoClue) {
		errs = append(errs, fmt.Errorf("remove out error: %w", err))
	}
	c.users.mapLock.Lock()
	prefix := tag + "|"
	for key := range c.users.uidMap {
		if strings.HasPrefix(key, prefix) {
			delete(c.users.uidMap, key)
		}
	}
	delete(c.nodeReportMinTrafficBytes, tag)
	c.users.mapLock.Unlock()
	if c.dispatcher != nil {
		c.dispatcher.Counter.Delete(tag)
		c.dispatcher.LinkManagers.Range(func(key, value interface{}) bool {
			if strings.HasPrefix(key.(string), prefix) {
				// Tombstone stays (see DelUsers): an in-flight
				// connection must not recreate a live manager
				// for a deleted node. AddUsers resets it if the
				// node/user comes back.
				value.(*dispatcher.LinkManager).CloseAll()
			}
			return true
		})
	}
	return errors.Join(errs...)
}

func (c *Xray) removeInbound(tag string) error {
	if c.ihm == nil {
		return xcommon.ErrNoClue
	}
	return c.ihm.RemoveHandler(context.Background(), tag)
}

func (c *Xray) removeOutbound(tag string) error {
	if c.ohm == nil {
		return xcommon.ErrNoClue
	}
	return c.ohm.RemoveHandler(context.Background(), tag)
}
