package node

import (
	"fmt"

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

func (n *Node) Start(nodes []conf.NodeConfig, core vCore.Core) error {
	n.controllers = nil
	// Reject duplicate node identities up front: two controllers
	// with the same tag (same custom Name, or same panel
	// host/type/id) overwrite each other's limiter and core node,
	// cross-attributing users and traffic.
	seenName := make(map[string]bool)
	seenPanel := make(map[string]bool)
	for i := range nodes {
		if name := nodes[i].Options.Name; name != "" {
			if seenName[name] {
				return fmt.Errorf("duplicate node Name %q in config", name)
			}
			seenName[name] = true
		}
		key := fmt.Sprintf("%s|%s|%d", nodes[i].ApiConfig.APIHost,
			nodes[i].ApiConfig.NodeType, nodes[i].ApiConfig.NodeID)
		if seenPanel[key] {
			return fmt.Errorf("duplicate node config for %s", key)
		}
		seenPanel[key] = true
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
	for _, c := range n.controllers {
		if c == nil {
			continue
		}
		if err := c.Close(); err != nil {
			// Do not panic: remaining controllers still need to close.
			log.WithError(err).Error("close node controller error")
		}
	}
	n.controllers = nil
}
