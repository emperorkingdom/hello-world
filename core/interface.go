package core

import (
	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/conf"
)

type AddUsersParams struct {
	Tag   string
	Users []panel.UserInfo
	*panel.NodeInfo
}

type Core interface {
	Start() error
	Close() error
	AddNode(tag string, info *panel.NodeInfo, config *conf.Options) error
	DelNode(tag string) error
	AddUsers(p *AddUsersParams) (added int, err error)
	GetUserTrafficSlice(tag string, reset bool) ([]panel.UserTraffic, error)
	DelUsers(users []panel.UserInfo, tag string, info *panel.NodeInfo) error
	Protocols() []string
	Type() string
}

// DrainFinalTraffic is optional for third-party cores. Keep their existing
// reset behavior until they implement a dedicated final drain.
func DrainFinalTraffic(c Core, tag string, uids map[int]bool) ([]panel.UserTraffic, error) {
	if d, ok := c.(interface {
		DrainFinalTraffic(string, map[int]bool) ([]panel.UserTraffic, error)
	}); ok {
		return d.DrainFinalTraffic(tag, uids)
	}
	return c.GetUserTrafficSlice(tag, true)
}
