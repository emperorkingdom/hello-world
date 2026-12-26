package node

import (
	"sync"
	"time"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/common/task"
	"github.com/emperorkingdom/hello-world/conf"
	vCore "github.com/emperorkingdom/hello-world/core"
	log "github.com/sirupsen/logrus"
)

func (c *Controller) startTasks(node *panel.NodeInfo) {
	// fetch node info task; normalize again here so a NodeInfo built
	// outside GetNodeInfo cannot start a tight poll/report loop.
	c.nodeInfoMonitorPeriodic = &task.Task{
		Interval: panel.NormalizePanelInterval(node.PullInterval),
		Execute:  c.nodeInfoMonitor,
	}
	// fetch user list task
	c.userReportPeriodic = &task.Task{
		Interval: panel.NormalizePanelInterval(node.PushInterval),
		Execute:  c.reportUserTrafficTask,
	}
	log.WithField("tag", c.tag).Info("Start monitor node status")
	// delay to start nodeInfoMonitor
	_ = c.nodeInfoMonitorPeriodic.Start(false)
	log.WithField("tag", c.tag).Info("Start report node status")
	_ = c.userReportPeriodic.Start(false)
	c.ensureRenewCertTask(node)
	c.startDynamicSpeedLimitTask()
}

// startDynamicSpeedLimitTask starts the dynamic speed limit checker
// when enabled in the local config. The feature is opt-in
// (EnableDynamicSpeedLimit, default off): a user whose accumulated
// traffic (filled by accumulateDynamicTraffic on every fresh drain
// from the core) reaches DynamicSpeedLimitConfig.Traffic bytes gets
// capped at DynamicSpeedLimitConfig.SpeedLimit (Mbps, same unit as
// the static limits) for ExpireTime minutes, checked every Periodic
// seconds. An incomplete/invalid config disables the feature with a
// loud log instead of, say, a zero threshold limiting every user.
func (c *Controller) startDynamicSpeedLimitTask() {
	if !c.LimitConfig.EnableDynamicSpeedLimit || c.dynamicSpeedLimitPeriodic != nil {
		return
	}
	cfg := c.LimitConfig.DynamicSpeedLimitConfig
	interval, ok := dynamicSpeedLimitInterval(cfg)
	if !ok {
		log.WithFields(log.Fields{
			"tag":    c.tag,
			"config": cfg,
		}).Error("Dynamic speed limit enabled but config invalid " +
			"(need Traffic>0, SpeedLimit>0, ExpireTime>0), feature disabled")
		return
	}
	if c.traffic == nil {
		c.traffic = make(map[string]int64)
	}
	c.dynamicSpeedLimitPeriodic = &task.Task{
		Interval: interval,
		Execute:  c.SpeedChecker,
	}
	log.Printf("[%s: %d] Start dynamic speed limit", c.apiClient.NodeType, c.apiClient.NodeId)
	_ = c.dynamicSpeedLimitPeriodic.Start(false)
}

// dynamicSpeedLimitConfigValid reports whether cfg can safely drive
// the checker/accumulator. Traffic<=0 would limit everyone,
// SpeedLimit<=0 would be a no-op limit, ExpireTime<=0 would expire
// before it ever applies.
func dynamicSpeedLimitConfigValid(cfg *conf.DynamicSpeedLimitConfig) bool {
	return cfg != nil && cfg.Traffic > 0 && cfg.SpeedLimit > 0 && cfg.ExpireTime > 0
}

// dynamicSpeedLimitInterval validates cfg and returns the checker
// interval: Periodic<=0 defaults to a minute, tiny values clamp to
// 5s (the checker holds c.mu), huge values cap at a day instead of
// overflowing time.Duration.
func dynamicSpeedLimitInterval(cfg *conf.DynamicSpeedLimitConfig) (time.Duration, bool) {
	if !dynamicSpeedLimitConfigValid(cfg) {
		return 0, false
	}
	switch {
	case cfg.Periodic <= 0:
		return time.Minute, true
	case cfg.Periodic < 5:
		return 5 * time.Second, true
	case cfg.Periodic > 24*60*60:
		return 24 * time.Hour, true
	default:
		return time.Duration(cfg.Periodic) * time.Second, true
	}
}

// dynamicExpireDuration converts ExpireTime (minutes) to a Duration,
// capped at 30 days so a huge config value cannot overflow.
func dynamicExpireDuration(minutes int) time.Duration {
	switch {
	case minutes <= 0:
		return 0
	case minutes > 30*24*60:
		return 30 * 24 * time.Hour
	default:
		return time.Duration(minutes) * time.Minute
	}
}

// ensureRenewCertTask starts the daily cert renewal task if the node
// uses TLS with an ACME cert mode and the task is not running yet.
// Called at startup and on every node change: previously a node that
// switched from reality/none to TLS (or whose cert mode needs ACME)
// after startup never got a renewal task and its cert expired.
func (c *Controller) ensureRenewCertTask(node *panel.NodeInfo) {
	if c.renewCertPeriodic != nil || node.Security != panel.Tls || c.CertConfig == nil {
		return
	}
	switch c.CertConfig.CertMode {
	case "dns", "http":
	default:
		// none/""/file/self need no ACME renewal; an unknown mode
		// is a config error requestCert already rejects, and must
		// not start a daily task that fails forever.
		return
	}
	c.renewCertPeriodic = &task.Task{
		Interval: time.Hour * 24,
		Execute:  c.renewCertTask,
	}
	log.WithField("tag", c.tag).Info("Start renew cert")
	_ = c.renewCertPeriodic.Start(true)
}

// pruneAliveMap drops alive entries for uids not in the user list
// when the panel sent far more entries than there are users. The
// alive map is retained in the limiter and consulted per
// connection; a panel returning ~1M entries (the decoder cap) for
// a node with a few thousand users is pure memory pressure, and
// unknown-uid entries can never match a connection anyway.
func pruneAliveMap(alive map[int]int, lists ...[]panel.UserInfo) map[int]int {
	if alive == nil {
		return nil
	}
	users := 0
	for _, list := range lists {
		if len(list) > users {
			users = len(list)
		}
	}
	if len(alive) <= 4*users+1024 {
		return alive
	}
	// Deleting keys leaves the original large map's backing storage live.
	// Walk just the known IDs and let the response map be collected.
	kept := make(map[int]int, users)
	for _, list := range lists {
		for _, u := range list {
			if count, ok := alive[u.Id]; ok {
				kept[u.Id] = count
			}
		}
	}
	return kept
}

func (c *Controller) nodeInfoMonitor() (err error) {
	if !c.monitorMu.TryLock() {
		return nil
	}
	defer c.monitorMu.Unlock()
	// Fetch from the panel without holding mu so a slow panel does not
	// block traffic reporting; only the state-mutation section below
	// is serialized with reportUserTrafficTask/SpeedChecker/Close.
	c.mu.Lock()
	tag := c.tag
	c.mu.Unlock()
	// Fetch node config, user list and alive list concurrently:
	// they are independent, and sequentially a slow panel (10s
	// client timeout each) delayed user sync — expired/over-
	// traffic users keeping access — by up to ~30s per cycle.
	// The resty client is safe for concurrent requests; etag
	// state is mutex-guarded in the panel client.
	var newN *panel.NodeInfo
	var newU []panel.UserInfo
	var newA map[int]int
	var nodeErr, userErr, aliveErr error
	var fetchWG sync.WaitGroup
	fetchWG.Add(3)
	go func() {
		defer fetchWG.Done()
		newN, nodeErr = c.apiClient.GetNodeInfo()
	}()
	go func() {
		defer fetchWG.Done()
		newU, userErr = c.apiClient.GetUserList()
	}()
	go func() {
		defer fetchWG.Done()
		newA, aliveErr = c.apiClient.FetchUserAlive()
	}()
	fetchWG.Wait()
	if nodeErr != nil {
		// Do not return: a failing config endpoint (intermittent
		// panel 500) must not block user sync, or expired/over-
		// traffic users keep access until the config endpoint
		// recovers. The node change, if any, is retried next cycle
		// (etag was not committed on error).
		c.logPanelFailure("node-info", tag, nodeErr, "Get node info failed, still syncing users")
		newN = nil
	}
	if userErr != nil {
		c.logPanelFailure("user-list", tag, userErr, "Get user list failed")
		if newN != nil {
			// Node config change was fetched (etag committed) but
			// not applied; force re-fetch next cycle or the change
			// is lost forever behind a 304.
			c.apiClient.ResetNodeEtag()
		}
		return nil
	}
	// Alive failure keeps previous alive data and must not block
	// applying node/user changes fetched above.
	if aliveErr != nil {
		c.logPanelFailure("alive-list", tag, aliveErr, "Get alive list failed, keeping previous")
		newA = nil
	}
	newA = pruneAliveMap(newA, newU, c.userList)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	if newN == nil && c.rebuildPending {
		// In particular, a 304 (or a reverted panel change) does not
		// imply the core still has the last committed users.
		newN = c.info
	}
	if newN != nil {
		if err := c.replaceNode(newN, newU, newA); err != nil {
			c.logPanelFailure("apply-node", c.tag, err, "Node update failed, retrying next pull")
			c.apiClient.ResetNodeEtag()
			c.apiClient.ResetUserEtag()
			// A failed config must not indefinitely postpone revocations.
			// Only reconcile a known-good old listener. Never grant a new
			// identity on a port that the panel meant to replace.
			if !c.rebuildPending && newU != nil {
				return c.applyUserDelta(retainedUsers(c.userList, newU), newA)
			}
			return nil
		}
		c.rebuildPending = false
		c.ensureRenewCertTask(newN)
		// Check interval (normalized: a panel value of 0/1s must not
		// turn into a tight poll/report loop)
		if pull := panel.NormalizePanelInterval(newN.PullInterval); c.nodeInfoMonitorPeriodic != nil && c.nodeInfoMonitorPeriodic.GetInterval() != pull {
			c.nodeInfoMonitorPeriodic.SetInterval(pull)
			c.nodeInfoMonitorPeriodic.Close()
			_ = c.nodeInfoMonitorPeriodic.Start(false)
		}
		if push := panel.NormalizePanelInterval(newN.PushInterval); c.userReportPeriodic != nil && c.userReportPeriodic.GetInterval() != push {
			c.userReportPeriodic.SetInterval(push)
			c.userReportPeriodic.Close()
			_ = c.userReportPeriodic.Start(false)
		}
		log.WithField("tag", c.tag).Infof("Added %d new users", len(c.userList))
		// exit
		return nil
	}
	return c.applyUserDelta(newU, newA)
}

// retainedUsers keeps current identities with their latest limits. A
// reassigned UUID or rotated credential must wait for a successful reload.
func retainedUsers(old, next []panel.UserInfo) []panel.UserInfo {
	current := make(map[int]string, len(old))
	for _, u := range old {
		current[u.Id] = u.Uuid
	}
	kept := make([]panel.UserInfo, 0, min(len(old), len(next)))
	for _, u := range next {
		if id, ok := current[u.Id]; ok && id == u.Uuid {
			kept = append(kept, u)
		}
	}
	return kept
}

// Caller holds c.mu. A nil list means 304, not a complete empty list.
func (c *Controller) applyUserDelta(newU []panel.UserInfo, newA map[int]int) (err error) {
	// Use the latest panel counts after applying any user replacements.
	defer c.limiter.SetAliveList(newA)
	// node no changed, check users. newU == nil means 304 unchanged;
	// an empty non-nil list means every user expired / ran out of
	// traffic and all of them must be deleted below.
	if newU == nil {
		return nil
	}
	deleted, added := compareUserList(c.userList, newU)
	if len(deleted) > 0 {
		c.drainTrafficToPending(deleted...)
		err = c.server.DelUsers(deleted, c.tag, c.info)
		if err != nil {
			c.logPanelFailure("apply-del-users", c.tag, err, "Delete users failed")
			c.apiClient.ResetUserEtag()
			c.rebuildPending = true
			return nil
		}
	}
	if len(added) > 0 {
		// have added users
		_, err = c.server.AddUsers(&vCore.AddUsersParams{
			Tag:      c.tag,
			NodeInfo: c.info,
			Users:    added,
		})
		if err != nil {
			c.logPanelFailure("apply-add-users", c.tag, err, "Add users failed")
			c.apiClient.ResetUserEtag()
			c.rebuildPending = true
			return nil
		}
	}
	if len(added) > 0 || len(deleted) > 0 {
		// update Limiter
		c.limiter.UpdateUser(c.tag, added, deleted)
		// clear traffic record
		if c.LimitConfig.EnableDynamicSpeedLimit {
			for i := range deleted {
				delete(c.traffic, deleted[i].Uuid)
			}
		}
	}
	c.userList = newU
	if len(added)+len(deleted) != 0 {
		log.WithField("tag", c.tag).
			Infof("%d user deleted, %d user added", len(deleted), len(added))
	}
	return nil
}

func (c *Controller) SpeedChecker() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	cfg := c.LimitConfig.DynamicSpeedLimitConfig
	if c.closed || c.limiter == nil || !dynamicSpeedLimitConfigValid(cfg) {
		return nil
	}
	if len(c.traffic) == 0 {
		// Nothing accumulated: skip building the known-user set
		// over the whole user list on every checker tick.
		return nil
	}
	// Prune accumulated entries for users who left (deleted, uuid
	// rotated): otherwise c.traffic grows without bound over time.
	known := make(map[string]struct{}, len(c.userList))
	for i := range c.userList {
		known[c.userList[i].Uuid] = struct{}{}
	}
	for u, t := range c.traffic {
		if _, ok := known[u]; !ok {
			delete(c.traffic, u)
			continue
		}
		if t >= cfg.Traffic {
			err := c.limiter.UpdateDynamicSpeedLimit(c.tag, u,
				cfg.SpeedLimit,
				time.Now().Add(dynamicExpireDuration(cfg.ExpireTime)))
			if err != nil {
				log.WithField("err", err).Error("Update dynamic speed limit failed")
			}
			// Reset the accumulator whether or not applying worked:
			// "not found" means the user is gone from the limiter,
			// and keeping the entry would retry (and log) forever.
			// Traffic used while limited re-accumulates and can
			// re-trigger, extending the limit.
			delete(c.traffic, u)
		}
	}
	return nil
}
