package xray

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/common/counter"
	"github.com/emperorkingdom/hello-world/common/format"
	vCore "github.com/emperorkingdom/hello-world/core"
	"github.com/emperorkingdom/hello-world/core/xray/app/dispatcher"
	"github.com/xtls/xray-core/common/protocol"
	"github.com/xtls/xray-core/proxy"
)

func (c *Xray) GetUserManager(tag string) (proxy.UserManager, error) {
	if c.ihm == nil {
		return nil, fmt.Errorf("xray core not started (handler not found: %s)", tag)
	}
	handler, err := c.ihm.GetHandler(context.Background(), tag)
	if err != nil {
		return nil, fmt.Errorf("no such inbound tag: %s", err)
	}
	inboundInstance, ok := handler.(proxy.GetInbound)
	if !ok {
		return nil, fmt.Errorf("handler %s is not implement proxy.GetInbound", tag)
	}
	userManager, ok := inboundInstance.GetInbound().(proxy.UserManager)
	if !ok {
		return nil, fmt.Errorf("handler %s is not implement proxy.UserManager", tag)
	}
	return userManager, nil
}

// xray-core validators report duplicates/missing users only via error
// strings ("User <email> already exists." / "User <email> not found.").
func isUserAlreadyExists(err error) bool {
	return err != nil && strings.Contains(err.Error(), "already exists")
}

func isUserNotFound(err error) bool {
	return err != nil && strings.Contains(err.Error(), "not found")
}

func isHandlerNotFound(err error) bool {
	return err != nil && strings.Contains(err.Error(), "handler not found")
}

// DelUsers is idempotent: users (or the whole inbound) that are already
// gone are treated as deleted, every user is attempted, and real errors
// are aggregated instead of aborting the batch midway. Local state
// (uidMap/counters/links) is only dropped for users actually removed,
// so a failed delete keeps traffic attribution and can be retried.
func (c *Xray) DelUsers(users []panel.UserInfo, tag string, _ *panel.NodeInfo) error {
	userManager, err := c.GetUserManager(tag)
	if err != nil {
		if !isHandlerNotFound(err) {
			return fmt.Errorf("get user manager error: %s", err)
		}
		// Inbound already removed: its users are gone with it, only
		// local cleanup remains.
		userManager = nil
	}
	c.users.mapLock.Lock()
	defer c.users.mapLock.Unlock()
	var errs []error
	for i := range users {
		user := format.UserTag(tag, users[i].Uuid)
		if userManager != nil {
			if err := userManager.RemoveUser(context.Background(), user); err != nil && !isUserNotFound(err) {
				errs = append(errs, fmt.Errorf("remove user %s: %w", user, err))
				continue
			}
		}
		delete(c.users.uidMap, user)
		if c.dispatcher != nil {
			if v, ok := c.dispatcher.Counter.Load(tag); ok {
				tc := v.(*counter.TrafficCounter)
				tc.Delete(user)
			}
			if v, ok := c.dispatcher.LinkManagers.Load(user); ok {
				// CloseAll leaves a tombstone in the map: deleting
				// the entry let a connection that passed the
				// limiter check just before deletion register a
				// fresh manager and survive. AddUsers resets the
				// tombstone when the user is re-added.
				v.(*dispatcher.LinkManager).CloseAll()
			}
		}
	}
	return errors.Join(errs...)
}

func (x *Xray) GetUserTrafficSlice(tag string, reset bool) ([]panel.UserTraffic, error) {
	return x.readTraffic(tag, reset, nil)
}

// DrainFinalTraffic ignores the periodic reporting threshold only for
// counters that are about to be removed. A nil UID set means all users.
func (x *Xray) DrainFinalTraffic(tag string, uids map[int]bool) ([]panel.UserTraffic, error) {
	return x.readTraffic(tag, true, func(uid int) bool { return uids == nil || uids[uid] })
}

func (x *Xray) readTraffic(tag string, reset bool, final func(int) bool) ([]panel.UserTraffic, error) {
	trafficSlice := make([]panel.UserTraffic, 0)
	if x.dispatcher == nil {
		return nil, nil
	}
	x.users.mapLock.RLock()
	defer x.users.mapLock.RUnlock()
	if v, ok := x.dispatcher.Counter.Load(tag); ok {
		c := v.(*counter.TrafficCounter)
		c.Counters.Range(func(key, value interface{}) bool {
			email := key.(string)
			uid := x.users.uidMap[email]
			if uid == 0 {
				c.Delete(email)
				return true
			}
			traffic := value.(*counter.TrafficStorage)
			var up, down int64
			if reset {
				var ok bool
				minBytes := x.nodeReportMinTrafficBytes[tag]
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
				if up+down <= x.nodeReportMinTrafficBytes[tag] {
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

// AddUsers is idempotent: users already present in the inbound (e.g. a
// retry after a partial failure) are skipped instead of failing the
// whole batch with "already exists". Every user is attempted, errors
// are aggregated, and uidMap is only written for users that are
// actually in the inbound, so failures leave no ghost mappings.
func (c *Xray) AddUsers(p *vCore.AddUsersParams) (added int, err error) {
	if p == nil || p.NodeInfo == nil {
		return 0, fmt.Errorf("add users: missing node info")
	}
	var users []*protocol.User
	infos := p.Users
	switch p.NodeInfo.Type {
	case "vmess":
		users = buildVmessUsers(p.Tag, p.Users)
	case "vless":
		if p.VAllss == nil {
			return 0, fmt.Errorf("add users: vless node %q missing v2ray params", p.Tag)
		}
		users = buildVlessUsers(p.Tag, p.Users, p.VAllss.Flow)
	case "trojan":
		users = buildTrojanUsers(p.Tag, p.Users)
	case "shadowsocks":
		if p.Shadowsocks == nil {
			return 0, fmt.Errorf("add users: shadowsocks node %q missing params", p.Tag)
		}
		users, infos = buildSSUsers(p.Tag,
			p.Users,
			p.Shadowsocks.Cipher,
			p.Shadowsocks.ServerKey)
	default:
		return 0, fmt.Errorf("unsupported node type: %s", p.NodeInfo.Type)
	}
	man, err := c.GetUserManager(p.Tag)
	if err != nil {
		return 0, fmt.Errorf("get user manager error: %s", err)
	}
	c.users.mapLock.Lock()
	defer c.users.mapLock.Unlock()
	var errs []error
	var addedEmails []string
	for i, u := range users {
		if man.GetUser(context.Background(), u.Email) != nil {
			// Already added by an earlier (partially failed) call.
			// Refresh the uid mapping in case the same uuid now
			// belongs to a different uid.
			c.users.uidMap[u.Email] = infos[i].Id
			added++
			addedEmails = append(addedEmails, u.Email)
			continue
		}
		mUser, err := u.ToMemoryUser()
		if err != nil {
			errs = append(errs, fmt.Errorf("build user %s: %w", u.Email, err))
			continue
		}
		if err := man.AddUser(context.Background(), mUser); err != nil {
			if isUserAlreadyExists(err) {
				c.users.uidMap[u.Email] = infos[i].Id
				added++
				addedEmails = append(addedEmails, u.Email)
				continue
			}
			errs = append(errs, fmt.Errorf("add user %s: %w", u.Email, err))
			continue
		}
		c.users.uidMap[u.Email] = infos[i].Id
		added++
		addedEmails = append(addedEmails, u.Email)
	}
	if c.dispatcher != nil {
		// Only users actually in the inbound get their tombstone
		// reset; a failed add must not resurrect link tracking
		// for a deleted user's in-flight connection.
		for _, email := range addedEmails {
			c.dispatcher.ResetLinkManager(email)
		}
	}
	return added, errors.Join(errs...)
}
