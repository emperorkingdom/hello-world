package node

import (
	"fmt"
	"strings"
	"sync"

	log "github.com/sirupsen/logrus"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/conf"
	vCore "github.com/emperorkingdom/hello-world/core"
)

type Node struct {
	controllers []*Controller
}

func New() *Node {
	return &Node{}
}

// normalizePanelIdentity canonicalizes the panel identity the way
// panel.New does (trim, strip trailing slash, lowercase type,
// v2ray->vmess) so duplicate detection cannot be bypassed by
// writing the same node as "VLESS" vs "vless" or with a trailing
// slash on ApiHost. Host case is folded too: DNS names are
// case-insensitive.
func normalizePanelIdentity(api conf.ApiConfig) (host, typ string) {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(api.APIHost), "/"))
	typ = strings.ToLower(strings.TrimSpace(api.NodeType))
	if typ == "v2ray" {
		typ = "vmess"
	}
	return host, typ
}

func (n *Node) Start(nodes []conf.NodeConfig, core vCore.Core) error {
	n.controllers = nil
	if len(nodes) == 0 {
		return fmt.Errorf("no nodes configured: check the \"Nodes\" list")
	}
	// Reject duplicate node identities up front: two controllers
	// with the same tag (same custom Name, or same panel
	// host/type/id) overwrite each other's limiter and core node,
	// cross-attributing users and traffic. A custom Name that
	// collides with another node's generated tag is the same bug
	// through a different door: the second controller registers
	// its limiter under the first node's tag, then its AddNode
	// fails on the duplicate tag and DeleteLimiter removes the
	// first node's limiter, rejecting all its connections.
	seenTag := make(map[string]bool)
	seenPanel := make(map[string]bool)
	for i := range nodes {
		host, typ := normalizePanelIdentity(nodes[i].ApiConfig)
		key := fmt.Sprintf("%s|%s|%d", host, typ, nodes[i].ApiConfig.NodeID)
		if seenPanel[key] {
			return fmt.Errorf("duplicate node config for %s", key)
		}
		seenPanel[key] = true
		tag := strings.TrimSpace(nodes[i].Options.Name)
		if tag == "" {
			// The tag buildNodeTag will generate, using the
			// normalized host/type panel.New stores.
			tag = fmt.Sprintf("[%s]-%s:%d",
				strings.TrimSuffix(strings.TrimSpace(nodes[i].ApiConfig.APIHost), "/"),
				typ, nodes[i].ApiConfig.NodeID)
		}
		if seenTag[tag] {
			return fmt.Errorf("duplicate node tag %q in config (check node Name values)", tag)
		}
		seenTag[tag] = true
	}
	for i := range nodes {
		p, err := panel.New(&nodes[i].ApiConfig)
		if err != nil {
			n.Close()
			return err
		}
		c := NewController(core, p, &nodes[i].Options)
		if err = c.Start(); err != nil {
			// Close already-started controllers; leaving nil entries
			// in the slice made Close() panic.
			n.Close()
			return fmt.Errorf("start node controller [%s-%s-%d] error: %s",
				nodes[i].ApiConfig.APIHost,
				nodes[i].ApiConfig.NodeType,
				nodes[i].ApiConfig.NodeID,
				err)
		}
		n.controllers = append(n.controllers, c)
	}
	return nil
}

func (n *Node) Close() {
	// Close controllers concurrently (bounded): each Close can
	// wait ~10s for an in-flight report plus ~10s for its final
	// report against a dead panel, so closing sequentially made
	// shutdown/reload take ~20s *per node* — with a handful of
	// nodes that exceeds systemd's default 90s stop timeout and
	// the process is SIGKILLed mid-report anyway. Controllers
	// are independent (own panel client, limiter tag, core node
	// tag; core DelNode implementations lock internally).
	controllers := n.controllers
	n.controllers = nil
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for _, c := range controllers {
		if c == nil {
			continue
		}
		wg.Add(1)
		go func(c *Controller) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if err := c.Close(); err != nil {
				// Do not panic: remaining controllers still
				// need to close.
				log.WithError(err).Error("close node controller error")
			}
		}(c)
	}
	wg.Wait()
}
