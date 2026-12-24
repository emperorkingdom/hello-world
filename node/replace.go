package node

import (
	"errors"
	"fmt"

	"github.com/emperorkingdom/hello-world/api/panel"
	vCore "github.com/emperorkingdom/hello-world/core"
	"github.com/emperorkingdom/hello-world/limiter"
	log "github.com/sirupsen/logrus"
)

// replaceNode runs under c.mu. Keep the last committed controller fields
// untouched until both the listener and its complete user list are ready.
func (c *Controller) replaceNode(next *panel.NodeInfo, users []panel.UserInfo, alive map[int]int) error {
	if users == nil {
		users = c.userList
	}
	if alive == nil && c.limiter != nil {
		alive = c.limiter.AliveSnapshot()
	}
	tag := c.tag
	if c.Options.Name == "" {
		tag = c.buildNodeTag(next)
	}
	candidate := limiter.NewLimiter(tag, &c.LimitConfig, users, alive)
	if err := candidate.UpdateRule(&next.Rules); err != nil {
		return fmt.Errorf("prepare rules: %w", err)
	}
	if next.Security == panel.Tls {
		if err := c.requestCert(); err != nil {
			return fmt.Errorf("prepare certificate: %w", err)
		}
	}
	// Only proceed on a failed drain when recovering a node that might
	// have already been removed by a previous failed transaction.
	if err := c.drainTrafficToPending(); err != nil && !c.rebuildPending {
		return fmt.Errorf("drain old node: %w", err)
	}
	if err := c.server.DelNode(c.tag); err != nil {
		c.rebuildPending = true
		return fmt.Errorf("remove old node: %w", err)
	}
	// Some cores look up the limiter while constructing an inbound.
	limiter.RegisterLimiter(tag, candidate)
	err := c.server.AddNode(tag, next, c.Options)
	if err == nil {
		_, err = c.server.AddUsers(&vCore.AddUsersParams{Tag: tag, Users: users, NodeInfo: next})
		if err == nil {
			if tag != c.tag {
				limiter.DeleteLimiter(c.tag)
			}
			c.tag, c.info, c.userList, c.limiter = tag, next, users, candidate
			return nil
		}
		if cleanup := c.server.DelNode(tag); cleanup != nil {
			err = errors.Join(err, fmt.Errorf("remove partial node: %w", cleanup))
		}
	}
	limiter.DeleteLimiter(tag)
	if c.limiter != nil {
		limiter.RegisterLimiter(c.tag, c.limiter)
	}
	c.rebuildPending = true
	if c.info == nil {
		return err
	}
	// Reuse the old limiter (including dynamic limits), not a newly created
	// approximation. A failed rollback is retried by the next monitor pass.
	rollback := c.server.AddNode(c.tag, c.info, c.Options)
	if rollback == nil {
		_, rollback = c.server.AddUsers(&vCore.AddUsersParams{Tag: c.tag, Users: c.userList, NodeInfo: c.info})
	}
	if rollback != nil {
		return errors.Join(err, fmt.Errorf("restore previous node: %w", rollback))
	}
	c.rebuildPending = false
	log.WithField("tag", c.tag).Warn("Restored previous node and users after reload failed")
	return err
}
