package node

import (
	"time"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/common/task"
	vCore "github.com/emperorkingdom/hello-world/core"
	"github.com/emperorkingdom/hello-world/limiter"
	log "github.com/sirupsen/logrus"
)

func (c *Controller) startTasks(node *panel.NodeInfo) {
	// fetch node info task
	c.nodeInfoMonitorPeriodic = &task.Task{
		Interval: node.PullInterval,
		Execute:  c.nodeInfoMonitor,
	}
	// fetch user list task
	c.userReportPeriodic = &task.Task{
		Interval: node.PushInterval,
		Execute:  c.reportUserTrafficTask,
	}
	log.WithField("tag", c.tag).Info("Start monitor node status")
	// delay to start nodeInfoMonitor
	_ = c.nodeInfoMonitorPeriodic.Start(false)
	log.WithField("tag", c.tag).Info("Start report node status")
	_ = c.userReportPeriodic.Start(false)
	c.ensureRenewCertTask(node)
	if c.LimitConfig.EnableDynamicSpeedLimit && c.LimitConfig.DynamicSpeedLimitConfig != nil {
		c.traffic = make(map[string]int64)
		c.dynamicSpeedLimitPeriodic = &task.Task{
			Interval: time.Duration(c.LimitConfig.DynamicSpeedLimitConfig.Periodic) * time.Second,
			Execute:  c.SpeedChecker,
		}
		log.Printf("[%s: %d] Start dynamic speed limit", c.apiClient.NodeType, c.apiClient.NodeId)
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
	case "none", "", "file", "self":
		return
	}
	c.renewCertPeriodic = &task.Task{
		Interval: time.Hour * 24,
		Execute:  c.renewCertTask,
	}
	log.WithField("tag", c.tag).Info("Start renew cert")
	_ = c.renewCertPeriodic.Start(true)
}

func (c *Controller) nodeInfoMonitor() (err error) {
	// Fetch from the panel without holding mu so a slow panel does not
	// block traffic reporting; only the state-mutation section below
	// is serialized with reportUserTrafficTask/SpeedChecker/Close.
	c.mu.Lock()
	tag := c.tag
	c.mu.Unlock()
	// get node info
	newN, err := c.apiClient.GetNodeInfo()
	if err != nil {
		log.WithFields(log.Fields{
			"tag": tag,
			"err": err,
		}).Error("Get node info failed")
		return nil
	}
	// get user info
	newU, err := c.apiClient.GetUserList()
	if err != nil {
		log.WithFields(log.Fields{
			"tag": tag,
			"err": err,
		}).Error("Get user list failed")
		return nil
	}
	// get user alive
	newA, err := c.apiClient.GetUserAlive()
	if err != nil {
		log.WithFields(log.Fields{
			"tag": tag,
			"err": err,
		}).Error("Get alive list failed")
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	if newN != nil {
		c.info = newN
		// nodeInfo changed
		if newU != nil {
			c.userList = newU
		}
		c.traffic = make(map[string]int64)
		// Drain counted traffic before deleting the node so it can
		// still be reported on the next push.
		c.drainTrafficToPending()
		oldTag := c.tag
		log.WithField("tag", c.tag).Info("Node changed, reload")
		err = c.server.DelNode(c.tag)
		if err != nil {
			// Do not panic the whole process for one node; keep the
			// old node running and retry on the next pull. Note the
			// panel etag was already committed, so force re-fetch by
			// relying on user-list changes; log loudly.
			log.WithFields(log.Fields{
				"tag": c.tag,
				"err": err,
			}).Error("Delete node failed, will retry next pull")
			c.apiClient.ResetNodeEtag()
			return nil
		}
		if len(c.Options.Name) == 0 {
			c.tag = c.buildNodeTag(newN)
		}
		// Always rebuild the limiter with the fresh user list. With a
		// custom Name this was skipped before, freezing the user set.
		limiter.DeleteLimiter(oldTag)
		c.limiter = limiter.AddLimiter(c.tag, &c.LimitConfig, c.userList, newA)
		c.limiter.SetAliveList(newA)
		// Update rule
		err = c.limiter.UpdateRule(&newN.Rules)
		if err != nil {
			log.WithFields(log.Fields{
				"tag": c.tag,
				"err": err,
			}).Error("Update Rule failed")
			c.apiClient.ResetNodeEtag()
			return nil
		}

		// check cert
		if newN.Security == panel.Tls {
			err = c.requestCert()
			if err != nil {
				log.WithFields(log.Fields{
					"tag": c.tag,
					"err": err,
				}).Error("Request cert failed")
				c.apiClient.ResetNodeEtag()
				return nil
			}
		}
		// add new node
		err = c.server.AddNode(c.tag, newN, c.Options)
		if err != nil {
			log.WithFields(log.Fields{
				"tag": c.tag,
				"err": err,
			}).Error("Add node failed")
			c.apiClient.ResetNodeEtag()
			return nil
		}
		_, err = c.server.AddUsers(&vCore.AddUsersParams{
			Tag:      c.tag,
			Users:    c.userList,
			NodeInfo: newN,
		})
		if err != nil {
			log.WithFields(log.Fields{
				"tag": c.tag,
				"err": err,
			}).Error("Add users failed")
			c.apiClient.ResetNodeEtag()
			return nil
		}
		c.ensureRenewCertTask(newN)
		// Check interval
		if c.nodeInfoMonitorPeriodic.GetInterval() != newN.PullInterval &&
			newN.PullInterval != 0 {
			c.nodeInfoMonitorPeriodic.SetInterval(newN.PullInterval)
			c.nodeInfoMonitorPeriodic.Close()
			_ = c.nodeInfoMonitorPeriodic.Start(false)
		}
		if c.userReportPeriodic.GetInterval() != newN.PushInterval &&
			newN.PushInterval != 0 {
			c.userReportPeriodic.SetInterval(newN.PushInterval)
			c.userReportPeriodic.Close()
			_ = c.userReportPeriodic.Start(false)
		}
		log.WithField("tag", c.tag).Infof("Added %d new users", len(c.userList))
		// exit
		return nil
	}
	c.limiter.SetAliveList(newA)
	// node no changed, check users. newU == nil means 304 unchanged;
	// an empty non-nil list means every user expired / ran out of
	// traffic and all of them must be deleted below.
	if newU == nil {
		return nil
	}
	deleted, added := compareUserList(c.userList, newU)
	if len(deleted) > 0 {
		c.drainTrafficToPending()
		err = c.server.DelUsers(deleted, c.tag, c.info)
		if err != nil {
			log.WithFields(log.Fields{
				"tag": c.tag,
				"err": err,
			}).Error("Delete users failed")
			c.apiClient.ResetUserEtag()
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
			log.WithFields(log.Fields{
				"tag": c.tag,
				"err": err,
			}).Error("Add users failed")
			c.apiClient.ResetUserEtag()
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
	if c.closed || c.limiter == nil || c.LimitConfig.DynamicSpeedLimitConfig == nil {
		return nil
	}
	for u, t := range c.traffic {
		if t >= c.LimitConfig.DynamicSpeedLimitConfig.Traffic {
			err := c.limiter.UpdateDynamicSpeedLimit(c.tag, u,
				c.LimitConfig.DynamicSpeedLimitConfig.SpeedLimit,
				time.Now().Add(time.Duration(c.LimitConfig.DynamicSpeedLimitConfig.ExpireTime)*time.Minute))
			if err != nil {
				log.WithField("err", err).Error("Update dynamic speed limit failed")
			}
			delete(c.traffic, u)
		}
	}
	return nil
}
