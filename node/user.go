package node

import (
	"math"

	"github.com/emperorkingdom/hello-world/api/panel"
	vCore "github.com/emperorkingdom/hello-world/core"
	log "github.com/sirupsen/logrus"
)

// Match the panel encoder: do not let corrupted or overflowing counters
// erase a positive pending balance.
func addBytes(a, b int64) int64 {
	a, b = max(a, 0), max(b, 0)
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// mergeTraffic sums traffic entries by UID, preserving first-seen
// order. Index-map + value slice instead of map[int]*UserTraffic:
// the pointer version allocated once per UID on every report cycle.
func mergeTraffic(lists ...[]panel.UserTraffic) []panel.UserTraffic {
	total := 0
	for _, list := range lists {
		total += len(list)
	}
	if total == 0 {
		return nil
	}
	index := make(map[int]int, total)
	out := make([]panel.UserTraffic, 0, total)
	for _, list := range lists {
		for _, t := range list {
			if i, ok := index[t.UID]; ok {
				out[i].Upload = addBytes(out[i].Upload, t.Upload)
				out[i].Download = addBytes(out[i].Download, t.Download)
			} else {
				t.Upload, t.Download = max(t.Upload, 0), max(t.Download, 0)
				index[t.UID] = len(out)
				out = append(out, t)
			}
		}
	}
	return out
}

// Bounds on the pending-online union. During a long panel outage
// pendingOnline accumulates every distinct IP seen; a user
// rotating IPv6 addresses (or many users behind churning NAT)
// would grow it — and the eventual report payload — without
// bound. Online IPs are ephemeral accounting, so dropping beyond
// the caps beats unbounded memory/payload growth.
const (
	maxPendingOnlineIPsPerUser = 4096
	maxPendingOnlineIPsTotal   = 200000
)

// mergeOnlineMaps unions uid->IPs maps with dedup, capped as above.
// Callers pass maps they own (the pending buffer is cleared by the
// caller, the fresh report map is built for this call), so a single
// in-cap, duplicate-free source is returned as-is: at 100k online
// users the previous implementation allocated a seen-map per user
// plus a full copy on every report cycle, even in the common
// no-pending case.
func mergeOnlineMaps(maps ...map[int][]string) map[int][]string {
	var single map[int][]string
	sources := 0
	entries := 0
	for _, m := range maps {
		if len(m) == 0 {
			continue
		}
		sources++
		single = m
		for _, ips := range m {
			entries += len(ips)
		}
	}
	if sources == 0 {
		return make(map[int][]string)
	}
	if sources == 1 && entries <= maxPendingOnlineIPsTotal && onlineMapClean(single) {
		return single
	}
	if entries > maxPendingOnlineIPsTotal {
		entries = maxPendingOnlineIPsTotal
	}
	out := make(map[int][]string)
	type uidIP struct {
		uid int
		ip  string
	}
	seen := make(map[uidIP]struct{}, entries)
	total := 0
	for _, m := range maps {
		for uid, ips := range m {
			for _, ip := range ips {
				if total >= maxPendingOnlineIPsTotal ||
					len(out[uid]) >= maxPendingOnlineIPsPerUser {
					continue
				}
				key := uidIP{uid, ip}
				if _, dup := seen[key]; dup {
					continue
				}
				seen[key] = struct{}{}
				out[uid] = append(out[uid], ip)
				total++
			}
		}
	}
	return out
}

// onlineMapClean reports whether m is within the per-user cap and
// has no duplicate IPs per user, so it can be used without copying.
func onlineMapClean(m map[int][]string) bool {
	for _, ips := range m {
		if len(ips) > maxPendingOnlineIPsPerUser {
			return false
		}
		if len(ips) <= 1 {
			continue
		}
		if len(ips) <= 8 {
			for i := range ips {
				for j := i + 1; j < len(ips); j++ {
					if ips[i] == ips[j] {
						return false
					}
				}
			}
			continue
		}
		seen := make(map[string]struct{}, len(ips))
		for _, ip := range ips {
			if _, dup := seen[ip]; dup {
				return false
			}
			seen[ip] = struct{}{}
		}
	}
	return true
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
	// are keyed by UUID. Building a UID->UUID map over the whole
	// user list (thousands) to resolve a handful of drained
	// entries dominated this path; only build it when the drain is
	// large enough to amortize. Linear scan keeps the last UUID
	// for a duplicated UID, matching the map version.
	var uuidByUID map[int]string
	if len(fresh) > 32 {
		uuidByUID = make(map[int]string, len(c.userList))
		for i := range c.userList {
			uuidByUID[c.userList[i].Id] = c.userList[i].Uuid
		}
	}
	lookup := func(uid int) (string, bool) {
		if uuidByUID != nil {
			uuid, ok := uuidByUID[uid]
			return uuid, ok
		}
		uuid, ok := "", false
		for i := range c.userList {
			if c.userList[i].Id == uid {
				uuid, ok = c.userList[i].Uuid, true
			}
		}
		return uuid, ok
	}
	if c.traffic == nil {
		c.traffic = make(map[string]int64)
	}
	for _, t := range fresh {
		if t.Upload < 0 || t.Download < 0 {
			continue
		}
		total := addBytes(t.Upload, t.Download)
		if total <= 0 {
			continue
		}
		uuid, ok := lookup(t.UID)
		if !ok || uuid == "" {
			// User already removed from the list; nothing to limit.
			continue
		}
		c.traffic[uuid] = addBytes(c.traffic[uuid], total)
	}
}

// drainTrafficToPending moves currently counted traffic into the
// pending buffer before users/node are deleted, so it is not lost.
// Caller must hold c.mu.
func (c *Controller) drainTrafficToPending(users ...panel.UserInfo) error {
	var ids map[int]bool
	if len(users) > 0 {
		ids = make(map[int]bool, len(users))
		for _, u := range users {
			ids[u.Id] = true
		}
	}
	t, err := vCore.DrainFinalTraffic(c.server, c.tag, ids)
	if err != nil {
		log.WithField("tag", c.tag).WithError(err).Error("final counter read failed")
		return err
	}
	if len(t) > 0 {
		c.accumulateDynamicTraffic(t)
		c.pendingTraffic = mergeTraffic(c.pendingTraffic, t)
	}
	return nil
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
	drained, readErr := c.server.GetUserTrafficSlice(c.tag, true)
	if readErr != nil {
		log.WithField("tag", c.tag).WithError(readErr).Error("read traffic failed")
	}
	// Only the fresh drain feeds the dynamic-limit accumulator;
	// pendingTraffic is a retry of already-counted traffic.
	c.accumulateDynamicTraffic(drained)
	queue := c.takeTraffic(drained)
	tag := c.tag
	lim := c.limiter
	minTraffic := c.Options.DeviceOnlineMinTraffic
	c.mu.Unlock()
	if err := c.pushTraffic(&queue); err != nil {
		c.mu.Lock()
		c.retryTraffic = queue.Retry
		c.pendingTraffic = mergeTraffic(c.pendingTraffic, queue.Waiting)
		c.mu.Unlock()
		c.logPanelFailureLevel("traffic-report", tag, err, "Traffic report or checkpoint failed", log.InfoLevel)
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
		// Online eligibility counts this interval only. Missing rows have
		// zero bytes, and replayed batches are not fresh usage.
		reported := 0
		eligible := make(map[int]bool)
		if minTraffic > 0 && onlineCount > 0 {
			for _, traffic := range drained {
				if addBytes(traffic.Upload, traffic.Download) >= minTraffic*1000 {
					eligible[traffic.UID] = true
				}
			}
		}
		data := make(map[int][]string)
		for _, online := range *onlineDevice {
			if minTraffic == 0 || eligible[online.UID] {
				data[online.UID] = append(data[online.UID], online.IP)
				reported++
			}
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
				c.logPanelFailureLevel("online-report", tag, err,
					"Report online users failed, will retry", log.InfoLevel)
			} else {
				log.WithField("tag", tag).Infof("Total %d online users, %d Reported", onlineCount, reported)
				log.WithField("tag", tag).Debugf("Online users: %+v", data)
			}
		}
	}

	return nil
}

// compareUserList diffs user lists by identity and limits. A user
// whose SpeedLimit or DeviceLimit changed, or whose uuid was reassigned
// to a different uid, shows up as deleted+added so the core and limiter
// entries are rebuilt; comparing only uuid+SpeedLimit silently kept the
// old device limit / uid mapping forever.
func compareUserList(old, new []panel.UserInfo) (deleted, added []panel.UserInfo) {
	// The panel usually emits stable order. Trim unchanged ends before
	// allocating the multiset. Edited or shuffled middles still use all
	// identity and limit fields, including multiplicity.
	for len(old) > 0 && len(new) > 0 && old[0] == new[0] {
		old, new = old[1:], new[1:]
	}
	for len(old) > 0 && len(new) > 0 && old[len(old)-1] == new[len(new)-1] {
		old, new = old[:len(old)-1], new[:len(new)-1]
	}
	if len(old) == 0 || len(new) == 0 {
		return append(deleted, old...), append(added, new...)
	}
	remaining := make(map[panel.UserInfo]int, len(old))
	for _, user := range old {
		remaining[user]++
	}
	for _, user := range new {
		if remaining[user] > 0 {
			remaining[user]--
		} else {
			added = append(added, user)
		}
	}
	for _, user := range old {
		if remaining[user] > 0 {
			remaining[user]--
			deleted = append(deleted, user)
		}
	}
	return deleted, added
}
