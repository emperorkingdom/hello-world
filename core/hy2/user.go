package hy2

import (
	"errors"
	"net"
	"sync"

	"github.com/apernet/hysteria/core/v2/server"
	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/common/counter"
	vCore "github.com/emperorkingdom/hello-world/core"
)

var _ server.Authenticator = &V2bX{}

// V2bX is the per-node authenticator: users of one node cannot
// authenticate on another node sharing the same core.
type V2bX struct {
	usersMap map[string]int
	mutex    sync.RWMutex
}

func (v *V2bX) Authenticate(addr net.Addr, auth string, tx uint64) (ok bool, id string) {
	v.mutex.RLock()
	defer v.mutex.RUnlock()
	if _, exists := v.usersMap[auth]; exists {
		return true, auth
	}
	return false, ""
}

func (h *Hysteria2) AddUsers(p *vCore.AddUsersParams) (added int, err error) {
	n, ok := h.getNode(p.Tag)
	if !ok {
		return 0, errors.New("the node is not have")
	}
	n.Auth.mutex.Lock()
	for _, user := range p.Users {
		n.Auth.usersMap[user.Uuid] = user.Id
	}
	n.Auth.mutex.Unlock()
	return len(p.Users), nil
}

func (h *Hysteria2) DelUsers(users []panel.UserInfo, tag string, _ *panel.NodeInfo) error {
	n, ok := h.getNode(tag)
	if !ok {
		return errors.New("the node is not have")
	}
	if v, ok := n.TrafficLogger.(*HookServer).Counter.Load(tag); ok {
		c := v.(*counter.TrafficCounter)
		for _, user := range users {
			c.Delete(user.Uuid)
		}
	}
	n.Auth.mutex.Lock()
	for _, user := range users {
		delete(n.Auth.usersMap, user.Uuid)
	}
	n.Auth.mutex.Unlock()
	return nil
}

func (h *Hysteria2) GetUserTrafficSlice(tag string, reset bool) ([]panel.UserTraffic, error) {
	n, ok := h.getNode(tag)
	if !ok {
		return nil, nil
	}
	hook := n.TrafficLogger.(*HookServer)
	trafficSlice := make([]panel.UserTraffic, 0)
	n.Auth.mutex.RLock()
	defer n.Auth.mutex.RUnlock()
	if v, ok := hook.Counter.Load(tag); ok {
		c := v.(*counter.TrafficCounter)
		c.Counters.Range(func(key, value interface{}) bool {
			uuid := key.(string)
			uid := n.Auth.usersMap[uuid]
			if uid == 0 {
				c.Delete(uuid)
				return true
			}
			traffic := value.(*counter.TrafficStorage)
			var up, down int64
			if reset {
				var ok bool
				up, down, ok = traffic.DrainAbove(hook.ReportMinTrafficBytes)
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
