package hy2

import (
	"fmt"
	"net"
	"sync"

	"github.com/apernet/hysteria/core/v2/server"
	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/common/counter"
	"github.com/emperorkingdom/hello-world/common/format"
	vCore "github.com/emperorkingdom/hello-world/core"
	"github.com/emperorkingdom/hello-world/limiter"
)

var _ server.Authenticator = &V2bX{}

// V2bX is the per-node authenticator: users of one node cannot
// authenticate on another node sharing the same core.
type V2bX struct {
	Tag      string
	usersMap map[string]authUser
	mutex    sync.RWMutex
}

type authUser struct {
	uid int
	// Construct once per active user, not once per QUIC chunk.
	limitKey string
}

// lookup never publishes a cached key for a user deleted during lock upgrade.
func (v *V2bX) lookup(id string) (authUser, bool) {
	v.mutex.RLock()
	u, ok := v.usersMap[id]
	v.mutex.RUnlock()
	if !ok || u.limitKey != "" {
		return u, ok
	}
	v.mutex.Lock()
	defer v.mutex.Unlock()
	u, ok = v.usersMap[id]
	if ok && u.limitKey == "" {
		u.limitKey = format.UserTag(v.Tag, id)
		v.usersMap[id] = u
	}
	return u, ok
}

func (v *V2bX) Authenticate(addr net.Addr, auth string, tx uint64) (ok bool, id string) {
	u, found := v.lookup(auth)
	if !found {
		return false, ""
	}
	// Device limit at auth time: identity is exact here (this
	// connection, this IP), unlike the old OverLimit flag consumed
	// by an unrelated connection's traffic chunk.
	if v.Tag != "" {
		lim, err := limiter.GetLimiter(v.Tag)
		if err != nil {
			return false, "" // fail closed
		}
		if _, reject := lim.CheckLimit(u.limitKey, extractIPFromAddr(addr), false, true); reject {
			return false, ""
		}
	}
	return true, auth
}

func (h *Hysteria2) AddUsers(p *vCore.AddUsersParams) (added int, err error) {
	n, ok := h.getNode(p.Tag)
	if !ok {
		return 0, fmt.Errorf("node %q not found", p.Tag)
	}
	n.Auth.mutex.Lock()
	for _, user := range p.Users {
		n.Auth.usersMap[user.Uuid] = authUser{uid: user.Id}
	}
	n.Auth.mutex.Unlock()
	return len(p.Users), nil
}

func (h *Hysteria2) DelUsers(users []panel.UserInfo, tag string, _ *panel.NodeInfo) error {
	n, ok := h.getNode(tag)
	if !ok {
		// Node already gone: its users are gone with it.
		return nil
	}
	// Remove from the authenticator first: new connections fail
	// auth, and LogTraffic starts returning false for existing
	// connections, which makes the server close them.
	n.Auth.mutex.Lock()
	for _, user := range users {
		delete(n.Auth.usersMap, user.Uuid)
	}
	n.Auth.mutex.Unlock()
	hook, _ := n.TrafficLogger.(*HookServer)
	if hook != nil {
		// Interrupt live TCP streams right away instead of
		// waiting for their next chunk to hit LogTraffic.
		uuids := make([]string, len(users))
		for i, user := range users {
			uuids[i] = user.Uuid
		}
		hook.closeUserStreams(uuids)
		if v, ok := hook.Counter.Load(tag); ok {
			if c, ok := v.(*counter.TrafficCounter); ok {
				for _, user := range users {
					c.Delete(user.Uuid)
				}
			}
		}
	}
	return nil
}

func (h *Hysteria2) GetUserTrafficSlice(tag string, reset bool) ([]panel.UserTraffic, error) {
	return h.readTraffic(tag, reset, nil)
}

// DrainFinalTraffic ignores the periodic reporting threshold only for
// counters that are about to be removed. A nil UID set means all users.
func (h *Hysteria2) DrainFinalTraffic(tag string, uids map[int]bool) ([]panel.UserTraffic, error) {
	return h.readTraffic(tag, true, func(uid int) bool { return uids == nil || uids[uid] })
}

func (h *Hysteria2) readTraffic(tag string, reset bool, final func(int) bool) ([]panel.UserTraffic, error) {
	n, ok := h.getNode(tag)
	if !ok {
		return nil, nil
	}
	hook, ok := n.TrafficLogger.(*HookServer)
	if !ok || hook == nil {
		return nil, nil
	}
	trafficSlice := make([]panel.UserTraffic, 0)
	n.Auth.mutex.RLock()
	defer n.Auth.mutex.RUnlock()
	if v, ok := hook.Counter.Load(tag); ok {
		c, ok := v.(*counter.TrafficCounter)
		if !ok {
			return nil, nil
		}
		c.Counters.Range(func(key, value interface{}) bool {
			uuid, ok := key.(string)
			if !ok {
				return true
			}
			uid := n.Auth.usersMap[uuid].uid
			if uid == 0 {
				c.Delete(uuid)
				return true
			}
			traffic, ok := value.(*counter.TrafficStorage)
			if !ok {
				return true
			}
			var up, down int64
			if reset {
				var ok bool
				minBytes := hook.ReportMinTrafficBytes
				if final != nil {
					if !final(uid) {
						return true
					}
					minBytes = 0
				}
				up, down, ok = traffic.DrainAbove(minBytes)
				if !ok {
					return true
				}
			} else {
				up = traffic.UpCounter.Load()
				down = traffic.DownCounter.Load()
				if up+down <= hook.ReportMinTrafficBytes {
					return true
				}
			}
			trafficSlice = append(trafficSlice, panel.UserTraffic{
				UID: uid, Upload: up, Download: down,
			})
			return true
		})
	}
	if len(trafficSlice) == 0 {
		return nil, nil
	}
	return trafficSlice, nil
}
