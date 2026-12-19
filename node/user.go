package node

import (
	"github.com/emperorkingdom/hello-world/api/panel"
	log "github.com/sirupsen/logrus"
)

// mergeTraffic sums traffic entries by UID.
func mergeTraffic(lists ...[]panel.UserTraffic) []panel.UserTraffic {
	byUID := make(map[int]*panel.UserTraffic)
	var order []int
	for _, list := range lists {
		for _, t := range list {
			if e, ok := byUID[t.UID]; ok {
				e.Upload += t.Upload
				e.Download += t.Download
			} else {
				cp := t
				byUID[t.UID] = &cp
				order = append(order, t.UID)
			}
		}
	}
	out := make([]panel.UserTraffic, 0, len(order))
	for _, uid := range order {
		out = append(out, *byUID[uid])
	}
	return out
}

// drainTrafficToPending moves currently counted traffic into the
// pending buffer before users/node are deleted, so it is not lost.
// Caller must hold c.mu.
func (c *Controller) drainTrafficToPending() {
	t, err := c.server.GetUserTrafficSlice(c.tag, true)
	if err == nil && len(t) > 0 {
		c.pendingTraffic = mergeTraffic(c.pendingTraffic, t)
	}
}

func (c *Controller) reportUserTrafficTask() (err error) {
	// Snapshot the traffic to report under mu (nodeInfoMonitor drains
	// into pendingTraffic under the same lock), but do the panel
	// network calls WITHOUT holding mu: with a hanging panel each
	// request can take Timeout*(retries+1), and holding mu that long
	// blocks user sync, node reload and Close for minutes. Traffic
	// drained by the monitor while a report is in flight lands in
	// pendingTraffic and is merged into the next report; a failed
	// report merges its snapshot back into pendingTraffic.
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	drained, _ := c.server.GetUserTrafficSlice(c.tag, true)
	userTraffic := mergeTraffic(c.pendingTraffic, drained)
	c.pendingTraffic = nil
	tag := c.tag
	lim := c.limiter
	minTraffic := c.Options.DeviceOnlineMinTraffic
	c.mu.Unlock()
	if len(userTraffic) > 0 {
		err = c.apiClient.ReportUserTraffic(userTraffic)
		if err != nil {
			// Keep for next report instead of dropping drained traffic.
			c.mu.Lock()
			c.pendingTraffic = mergeTraffic(c.pendingTraffic, userTraffic)
			c.mu.Unlock()
			log.WithFields(log.Fields{
				"tag": tag,
				"err": err,
			}).Info("Report user traffic failed, will retry")
		} else {
			log.WithField("tag", tag).Infof("Report %d users traffic", len(userTraffic))
			log.WithField("tag", tag).Debugf("User traffic: %+v", userTraffic)
		}
	}

	if onlineDevice, err := lim.GetOnlineDevice(); err != nil {
		log.Print(err)
	} else if len(*onlineDevice) > 0 {
		// Only report user has traffic > 100kb to allow ping test
		var result []panel.OnlineUser
		var nocountUID = make(map[int]struct{})
		for _, traffic := range userTraffic {
			total := traffic.Upload + traffic.Download
			if total < int64(minTraffic*1000) {
				nocountUID[traffic.UID] = struct{}{}
			}
		}
		for _, online := range *onlineDevice {
			if _, ok := nocountUID[online.UID]; !ok {
				result = append(result, online)
			}
		}
		data := make(map[int][]string)
		for _, onlineuser := range result {
			// json structure: { UID1:["ip1","ip2"],UID2:["ip3","ip4"] }
			data[onlineuser.UID] = append(data[onlineuser.UID], onlineuser.IP)
		}
		if err = c.apiClient.ReportNodeOnlineUsers(&data); err != nil {
			log.WithFields(log.Fields{
				"tag": tag,
				"err": err,
			}).Info("Report online users failed")
		} else {
			log.WithField("tag", tag).Infof("Total %d online users, %d Reported", len(*onlineDevice), len(result))
			log.WithField("tag", tag).Debugf("Online users: %+v", data)
		}
	}

	userTraffic = nil
	return nil
}

// compareUserList diffs user lists by identity and limits. A user
// whose SpeedLimit or DeviceLimit changed, or whose uuid was reassigned
// to a different uid, shows up as deleted+added so the core and limiter
// entries are rebuilt; comparing only uuid+SpeedLimit silently kept the
// old device limit / uid mapping forever.
func compareUserList(old, new []panel.UserInfo) (deleted, added []panel.UserInfo) {
	type userKey struct {
		uuid        string
		id          int
		speedLimit  int
		deviceLimit int
	}
	keyOf := func(u panel.UserInfo) userKey {
		return userKey{u.Uuid, u.Id, u.SpeedLimit, u.DeviceLimit}
	}
	remaining := make(map[userKey]int, len(old))
	for _, user := range old {
		remaining[keyOf(user)]++
	}
	for _, user := range new {
		key := keyOf(user)
		if remaining[key] > 0 {
			remaining[key]--
		} else {
			added = append(added, user)
		}
	}
	for _, user := range old {
		key := keyOf(user)
		if remaining[key] > 0 {
			remaining[key]--
			deleted = append(deleted, user)
		}
	}
	return deleted, added
}
