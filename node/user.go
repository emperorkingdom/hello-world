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

// mergeOnlineMaps unions uid->IPs maps with dedup.
func mergeOnlineMaps(maps ...map[int][]string) map[int][]string {
	out := make(map[int][]string)
	seen := make(map[int]map[string]bool)
	for _, m := range maps {
		for uid, ips := range m {
			if seen[uid] == nil {
				seen[uid] = make(map[string]bool)
			}
			for _, ip := range ips {
				if !seen[uid][ip] {
					seen[uid][ip] = true
					out[uid] = append(out[uid], ip)
				}
			}
		}
	}
	return out
}

// accumulateDynamicTraffic adds freshly drained traffic to the
// per-user accumulator SpeedChecker compares against the dynamic
// speed limit threshold. Call it exactly once per drain from the
// core (never for pendingTraffic retries, which would double
// count). Caller must hold c.mu.
func (c *Controller) accumulateDynamicTraffic(fresh []panel.UserTraffic) {
	if len(fresh) == 0 || !c.LimitConfig.EnableDynamicSpeedLimit ||
		!dynamicSpeedLimitConfigValid(c.LimitConfig.DynamicSpeedLimitConfig) {
		return
	}
	// Drained traffic is keyed by UID; the accumulator and limiter
	// are keyed by UUID. If the panel ever lists a UID twice, the
	// last UUID wins.
	uuidByUID := make(map[int]string, len(c.userList))
	for i := range c.userList {
		uuidByUID[c.userList[i].Id] = c.userList[i].Uuid
	}
	if c.traffic == nil {
		c.traffic = make(map[string]int64)
	}
	for _, t := range fresh {
		if t.Upload < 0 || t.Download < 0 {
			continue
		}
		total := t.Upload + t.Download
		if total <= 0 {
			continue
		}
		uuid, ok := uuidByUID[t.UID]
		if !ok || uuid == "" {
			// User already removed from the list; nothing to limit.
			continue
		}
		c.traffic[uuid] += total
	}
}

// drainTrafficToPending moves currently counted traffic into the
// pending buffer before users/node are deleted, so it is not lost.
// Caller must hold c.mu.
func (c *Controller) drainTrafficToPending() {
	t, err := c.server.GetUserTrafficSlice(c.tag, true)
	if err == nil && len(t) > 0 {
		c.accumulateDynamicTraffic(t)
		c.pendingTraffic = mergeTraffic(c.pendingTraffic, t)
	}
}

func (c *Controller) reportUserTrafficTask() (err error) {
	// Single-flight: an interval change (or a short push interval
	// with a hanging panel) can start a second execution while the
	// first is still in its network phase. Skip instead of queueing
	// a stale execution; the next cycle is the natural retry and
	// traffic stays in the core counters / pendingTraffic meanwhile.
	if !c.reportMu.TryLock() {
		return nil
	}
	defer c.reportMu.Unlock()
	// Snapshot the traffic to report under mu (nodeInfoMonitor drains
	// into pendingTraffic under the same lock), but do the panel
	// network calls WITHOUT holding mu: with a hanging panel each
	// request can take the full client timeout, and holding mu that
	// long blocks user sync, node reload and Close. Traffic drained
	// by the monitor while a report is in flight lands in
	// pendingTraffic and is merged into the next report; a failed
	// report merges its snapshot back into pendingTraffic. Close
	// waits on reportWG, so a merge-back that races Close is picked
	// up by Close's final report instead of being lost.
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.reportWG.Add(1)
	defer c.reportWG.Done()
	drained, _ := c.server.GetUserTrafficSlice(c.tag, true)
	// Only the fresh drain feeds the dynamic-limit accumulator;
	// pendingTraffic is a retry of already-counted traffic.
	c.accumulateDynamicTraffic(drained)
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

	if lim == nil {
		// Controller not fully started; traffic above was still
		// reported, there is just no online-device state to send.
		return nil
	}
	// Online IPs are ephemeral: if Close started while the traffic
	// report was in flight, skip this phase instead of touching a
	// limiter that is about to be deleted and making Close wait for
	// a second panel POST whose result nobody will retry.
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return nil
	}
	if onlineDevice, err := lim.GetOnlineDevice(); err != nil {
		log.Print(err)
	} else {
		onlineCount := len(*onlineDevice)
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
		c.mu.Lock()
		data = mergeOnlineMaps(c.pendingOnline, data)
		c.pendingOnline = nil
		c.mu.Unlock()
		if len(data) > 0 {
			if err = c.apiClient.ReportNodeOnlineUsers(&data); err != nil {
				c.mu.Lock()
				c.pendingOnline = mergeOnlineMaps(c.pendingOnline, data)
				c.mu.Unlock()
				log.WithFields(log.Fields{
					"tag": tag,
					"err": err,
				}).Info("Report online users failed, will retry")
			} else {
				log.WithField("tag", tag).Infof("Total %d online users, %d Reported", onlineCount, len(result))
				log.WithField("tag", tag).Debugf("Online users: %+v", data)
			}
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
