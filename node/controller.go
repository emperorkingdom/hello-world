package node

import (
	"fmt"
	"sync"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/common/task"
	"github.com/emperorkingdom/hello-world/conf"
	vCore "github.com/emperorkingdom/hello-world/core"
	"github.com/emperorkingdom/hello-world/limiter"
	log "github.com/sirupsen/logrus"
)

type Controller struct {
	server    vCore.Core
	apiClient *panel.Client
	// mu serializes the periodic tasks (nodeInfoMonitor,
	// reportUserTrafficTask, SpeedChecker) and Close, which otherwise
	// concurrently read/write tag, limiter, userList, info, traffic
	// and pendingTraffic. Helpers such as drainTrafficToPending
	// assume mu is held. Lock ordering: mu -> core/limiter/task
	// internal locks; nothing holding those calls back into the
	// controller, so this cannot deadlock.
	mu      sync.Mutex
	closed  bool
	tag     string
	limiter *limiter.Limiter
	traffic map[string]int64
	// pendingTraffic holds drained traffic whose report to the panel
	// failed; it is merged into the next report instead of being lost.
	pendingTraffic            []panel.UserTraffic
	userList                  []panel.UserInfo
	aliveMap                  map[int]int
	info                      *panel.NodeInfo
	nodeInfoMonitorPeriodic   *task.Task
	userReportPeriodic        *task.Task
	renewCertPeriodic         *task.Task
	dynamicSpeedLimitPeriodic *task.Task
	onlineIpReportPeriodic    *task.Task
	*conf.Options
}

// NewController return a Node controller with default parameters.
func NewController(server vCore.Core, api *panel.Client, config *conf.Options) *Controller {
	controller := &Controller{
		server:    server,
		Options:   config,
		apiClient: api,
	}
	return controller
}

// Start implement the Start() function of the service interface
func (c *Controller) Start() error {
	// First fetch Node Info
	var err error
	node, err := c.apiClient.GetNodeInfo()
	if err != nil {
		return fmt.Errorf("get node info error: %s", err)
	}
	// Update user
	c.userList, err = c.apiClient.GetUserList()
	if err != nil {
		return fmt.Errorf("get user list error: %s", err)
	}
	// Zero users is legitimate (all expired / over traffic): start
	// the node anyway so users who subscribe later are picked up by
	// the monitor instead of the node staying down until restart.
	c.aliveMap, err = c.apiClient.GetUserAlive()
	if err != nil {
		return fmt.Errorf("failed to get user alive list: %s", err)
	}
	if len(c.Options.Name) == 0 {
		c.tag = c.buildNodeTag(node)
	} else {
		c.tag = c.Options.Name
	}

	// add limiter
	l := limiter.AddLimiter(c.tag, &c.LimitConfig, c.userList, c.aliveMap)
	// add rule limiter
	if err = l.UpdateRule(&node.Rules); err != nil {
		return fmt.Errorf("update rule error: %s", err)
	}
	c.limiter = l
	if node.Security == panel.Tls {
		err = c.requestCert()
		if err != nil {
			return fmt.Errorf("request cert error: %s", err)
		}
	}
	// Add new tag
	err = c.server.AddNode(c.tag, node, c.Options)
	if err != nil {
		limiter.DeleteLimiter(c.tag)
		return fmt.Errorf("add new node error: %s", err)
	}
	added, err := c.server.AddUsers(&vCore.AddUsersParams{
		Tag:      c.tag,
		Users:    c.userList,
		NodeInfo: node,
	})
	if err != nil {
		_ = c.server.DelNode(c.tag)
		limiter.DeleteLimiter(c.tag)
		return fmt.Errorf("add users error: %s", err)
	}
	log.WithField("tag", c.tag).Infof("Added %d new users", added)
	c.info = node
	c.startTasks(node)
	return nil
}

// Close implement the Close() function of the service interface
func (c *Controller) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Mark closed first: a task goroutine that is still fetching from
	// the panel must not resurrect the node once it acquires mu.
	c.closed = true
	// Best-effort final traffic report: without it, everything since
	// the last push (plus any pending retry buffer) is lost on every
	// shutdown and config reload.
	c.drainTrafficToPending()
	if len(c.pendingTraffic) > 0 {
		if err := c.apiClient.ReportUserTraffic(c.pendingTraffic); err != nil {
			log.WithFields(log.Fields{
				"tag": c.tag,
				"err": err,
			}).Error("final traffic report on close failed")
		} else {
			c.pendingTraffic = nil
		}
	}
	limiter.DeleteLimiter(c.tag)
	if c.nodeInfoMonitorPeriodic != nil {
		c.nodeInfoMonitorPeriodic.Close()
	}
	if c.userReportPeriodic != nil {
		c.userReportPeriodic.Close()
	}
	if c.renewCertPeriodic != nil {
		c.renewCertPeriodic.Close()
	}
	if c.dynamicSpeedLimitPeriodic != nil {
		c.dynamicSpeedLimitPeriodic.Close()
	}
	if c.onlineIpReportPeriodic != nil {
		c.onlineIpReportPeriodic.Close()
	}
	err := c.server.DelNode(c.tag)
	if err != nil {
		return fmt.Errorf("del node error: %s", err)
	}
	return nil
}

func (c *Controller) buildNodeTag(node *panel.NodeInfo) string {
	return fmt.Sprintf("[%s]-%s:%d", c.apiClient.APIHost, node.Type, node.Id)
}
