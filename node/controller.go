package node

import (
	"fmt"
	"sync"
	"time"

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
	// mu serializes the state-mutation sections of the periodic
	// tasks (nodeInfoMonitor, reportUserTrafficTask, SpeedChecker)
	// and Close, which otherwise concurrently read/write tag,
	// limiter, userList, info, traffic and pendingTraffic; panel
	// network calls happen outside mu. Helpers such as
	// drainTrafficToPending assume mu is held. Lock ordering:
	// reportMu -> mu -> core/limiter/task internal locks; nothing
	// holding those calls back into the controller, so this cannot
	// deadlock. Close never holds mu or reportMu while waiting on
	// reportWG.
	mu     sync.Mutex
	closed bool
	// closeDone is closed when the first Close() finishes; a second
	// (or concurrent) Close waits on it and returns nil instead of
	// deleting the node / reporting traffic twice.
	closeDone chan struct{}
	// reportMu is the single-flight lock for reportUserTrafficTask:
	// an interval change restarts the periodic task while the old
	// execution may still be in its (lock-free) network phase, and
	// two overlapping reports would drain/report concurrently.
	reportMu sync.Mutex
	// monitorMu is the single-flight lock for nodeInfoMonitor.
	// The task normally cannot overlap itself, but an interval
	// change restarts it while a previous execution may still be
	// in its (lock-free) panel-fetch phase; two overlapping
	// monitors could then apply stale node/user data out of order
	// and consume each other's etags. A second execution skips;
	// the next cycle is the natural retry.
	monitorMu sync.Mutex
	// renewMu is the single-flight lock for renewCertTask: an ACME
	// operation can take minutes, and overlapping executions (task
	// restart, interval change) would race the cert files and the
	// node reload. A second execution skips; the next daily run
	// retries.
	renewMu sync.Mutex
	// newLego builds the ACME client for requestCert/renewCertTask;
	// nil means NewLego. Tests inject a fake-backed Lego.
	newLego func(*conf.CertConfig) (*Lego, error)
	// reportWG counts report executions in flight. Close sets
	// closed under mu, then waits on reportWG WITHOUT holding mu
	// (a failing in-flight report needs mu to merge its snapshot
	// back into pendingTraffic) before doing the final drain and
	// report, so that traffic is neither lost nor reported after
	// the node is deleted. Add(1) happens under mu after the
	// closed check, so no Add can race Close's Wait.
	reportWG sync.WaitGroup
	tag      string
	limiter  *limiter.Limiter
	traffic  map[string]int64
	// pendingTraffic holds drained traffic whose report to the panel
	// failed; it is merged into the next report instead of being lost.
	pendingTraffic []panel.UserTraffic
	// pendingOnline holds online-user IPs whose report failed
	// (panel unreachable); merged into the next report so online
	// counts do not vanish during an outage. GetOnlineDevice drains
	// destructively, so without this the snapshot was lost.
	pendingOnline             map[int][]string
	userList                  []panel.UserInfo
	aliveMap                  map[int]int
	info                      *panel.NodeInfo
	nodeInfoMonitorPeriodic   *task.Task
	userReportPeriodic        *task.Task
	renewCertPeriodic         *task.Task
	dynamicSpeedLimitPeriodic *task.Task
	onlineIpReportPeriodic    *task.Task
	// errThrottle rate-limits repeated panel-failure logs.
	errThrottle *logThrottle
	*conf.Options
}

// NewController return a Node controller with default parameters.
func NewController(server vCore.Core, api *panel.Client, config *conf.Options) *Controller {
	controller := &Controller{
		server:      server,
		Options:     config,
		apiClient:   api,
		errThrottle: newLogThrottle(time.Minute),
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
	if node == nil {
		return fmt.Errorf("get node info error: empty response (304 on first fetch?)")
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
		// Alive list only feeds device-limit accounting; starting
		// without it beats not starting at all.
		log.WithField("err", err).Error("get user alive list failed, starting without it")
		c.aliveMap = nil
		err = nil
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
		limiter.DeleteLimiter(c.tag)
		return fmt.Errorf("update rule error: %s", err)
	}
	c.limiter = l
	if node.Security == panel.Tls {
		err = c.requestCert()
		if err != nil {
			// Do not leak the registered limiter: a failed Start
			// is not followed by Close (the controller is never
			// appended), so nothing else would remove it and a
			// retry with the same tag would inherit stale state.
			limiter.DeleteLimiter(c.tag)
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

// Close implement the Close() function of the service interface.
// It is idempotent: concurrent or repeated calls wait for the first
// one and return nil.
func (c *Controller) Close() error {
	c.mu.Lock()
	if c.closed {
		done := c.closeDone
		c.mu.Unlock()
		if done != nil {
			<-done
		}
		return nil
	}
	// Mark closed first: a task goroutine that is still fetching from
	// the panel must not resurrect the node once it acquires mu, and
	// no new report execution may register itself in reportWG.
	c.closed = true
	c.closeDone = make(chan struct{})
	done := c.closeDone
	c.mu.Unlock()
	defer close(done)

	// Wait for an in-flight traffic/online report to finish. Its
	// snapshot was already taken out of pendingTraffic and drained
	// from the core, so without this wait a failed report would
	// merge its traffic back into a dead controller (lost), and a
	// successful one would land after DelNode / after a reloaded
	// controller for the same node started reporting. The wait is
	// bounded by the panel client timeout (traffic + online POST).
	// mu must not be held here: the report needs it to merge back.
	c.reportWG.Wait()

	c.mu.Lock()
	defer c.mu.Unlock()
	// Stop the periodic tasks before the final report so no new
	// execution starts during it (task Close does not wait for a
	// running Execute, but the closed flag makes those no-op).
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
	// Best-effort final traffic report: without it, everything since
	// the last push (plus any pending retry buffer, including a
	// just-failed in-flight report merged back above) is lost on
	// every shutdown and config reload.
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
	err := c.server.DelNode(c.tag)
	if err != nil {
		return fmt.Errorf("del node error: %s", err)
	}
	return nil
}

func (c *Controller) buildNodeTag(node *panel.NodeInfo) string {
	return fmt.Sprintf("[%s]-%s:%d", c.apiClient.APIHost, node.Type, node.Id)
}
