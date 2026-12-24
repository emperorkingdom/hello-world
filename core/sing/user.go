package sing

import (
	"encoding/base64"
	"errors"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/common/counter"
	"github.com/emperorkingdom/hello-world/common/format"
	"github.com/emperorkingdom/hello-world/core"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/protocol/anytls"
	"github.com/sagernet/sing-box/protocol/hysteria"
	"github.com/sagernet/sing-box/protocol/hysteria2"
	"github.com/sagernet/sing-box/protocol/shadowsocks"
	"github.com/sagernet/sing-box/protocol/trojan"
	"github.com/sagernet/sing-box/protocol/tuic"
	"github.com/sagernet/sing-box/protocol/vless"
	"github.com/sagernet/sing-box/protocol/vmess"
)

func (b *Sing) AddUsers(p *core.AddUsersParams) (added int, err error) {
	if p == nil || p.NodeInfo == nil {
		return 0, errors.New("add users: missing node info")
	}
	in, found := b.box.Inbound().Get(p.Tag)
	if !found {
		return 0, errors.New("the inbound not found")
	}
	// The type assertions below panic if the existing inbound is a
	// different protocol than NodeInfo claims (stale inbound from
	// a previous node incarnation, static OriginalPath inbound
	// with the same tag). Fail the sync instead of crashing.
	if in.Type() != p.NodeInfo.Type {
		return 0, errors.New("inbound type mismatch for tag " + p.Tag +
			": existing " + in.Type() + ", node " + p.NodeInfo.Type)
	}
	// Hold mapLock across the inbound update so Add/Del/traffic-slice
	// stay serialized, but only write uidMap after the inbound has
	// accepted the users: writing it first left ghost mappings (and
	// misattributed traffic) when AddUsers failed.
	b.users.mapLock.Lock()
	defer b.users.mapLock.Unlock()
	switch p.NodeInfo.Type {
	case "vless":
		us := make([]option.VLESSUser, len(p.Users))
		for i := range p.Users {
			us[i] = option.VLESSUser{
				Name: p.Users[i].Uuid,
				Flow: p.VAllss.Flow,
				UUID: p.Users[i].Uuid,
			}
		}
		err = in.(*vless.Inbound).AddUsers(us)
	case "vmess":
		us := make([]option.VMessUser, len(p.Users))
		for i := range p.Users {
			us[i] = option.VMessUser{
				Name: p.Users[i].Uuid,
				UUID: p.Users[i].Uuid,
			}
		}
		err = in.(*vmess.Inbound).AddUsers(us)
	case "shadowsocks":
		us := make([]option.ShadowsocksUser, len(p.Users))
		for i := range p.Users {
			var password = p.Users[i].Uuid
			switch p.Shadowsocks.Cipher {
			case "2022-blake3-aes-128-gcm":
				if len(password) < 16 {
					return 0, errors.New("uuid too short for shadowsocks 2022 cipher")
				}
				password = base64.StdEncoding.EncodeToString([]byte(password[:16]))
			case "2022-blake3-aes-256-gcm":
				if len(password) < 32 {
					return 0, errors.New("uuid too short for shadowsocks 2022 cipher")
				}
				password = base64.StdEncoding.EncodeToString([]byte(password[:32]))
			}
			us[i] = option.ShadowsocksUser{
				Name:     p.Users[i].Uuid,
				Password: password,
			}
		}
		err = in.(*shadowsocks.MultiInbound).AddUsers(us)
	case "trojan":
		us := make([]option.TrojanUser, len(p.Users))
		for i := range p.Users {
			us[i] = option.TrojanUser{
				Name:     p.Users[i].Uuid,
				Password: p.Users[i].Uuid,
			}
		}
		err = in.(*trojan.Inbound).AddUsers(us)
	case "tuic":
		us := make([]option.TUICUser, len(p.Users))
		id := make([]int, len(p.Users))
		for i := range p.Users {
			us[i] = option.TUICUser{
				Name:     p.Users[i].Uuid,
				UUID:     p.Users[i].Uuid,
				Password: p.Users[i].Uuid,
			}
			id[i] = p.Users[i].Id
		}
		err = in.(*tuic.Inbound).AddUsers(us, id)
	case "hysteria":
		us := make([]option.HysteriaUser, len(p.Users))
		for i := range p.Users {
			us[i] = option.HysteriaUser{
				Name:       p.Users[i].Uuid,
				AuthString: p.Users[i].Uuid,
			}
		}
		err = in.(*hysteria.Inbound).AddUsers(us)
	case "hysteria2":
		us := make([]option.Hysteria2User, len(p.Users))
		id := make([]int, len(p.Users))
		for i := range p.Users {
			us[i] = option.Hysteria2User{
				Name:     p.Users[i].Uuid,
				Password: p.Users[i].Uuid,
			}
			id[i] = p.Users[i].Id
		}
		err = in.(*hysteria2.Inbound).AddUsers(us, id)
	case "anytls":
		us := make([]option.AnyTLSUser, len(p.Users))
		for i := range p.Users {
			us[i] = option.AnyTLSUser{
				Name:     p.Users[i].Uuid,
				Password: p.Users[i].Uuid,
			}
		}
		err = in.(*anytls.Inbound).AddUsers(us)
	default:
		return 0, errors.New("unsupported node type: " + p.NodeInfo.Type)
	}
	if err != nil {
		return 0, err
	}
	for i := range p.Users {
		b.users.uidMap[format.UserTag(p.Tag, p.Users[i].Uuid)] = p.Users[i].Id
	}
	return len(p.Users), nil
}

func (b *Sing) GetUserTraffic(tag, uuid string, reset bool) (up int64, down int64) {
	if v, ok := b.hookServer.counter.Load(tag); ok {
		c := v.(*counter.TrafficCounter)
		if reset {
			if v2, ok := c.Counters.Load(uuid); ok {
				up, down = v2.(*counter.TrafficStorage).Drain()
			}
		} else {
			up = c.GetUpCount(uuid)
			down = c.GetDownCount(uuid)
		}
		return
	}
	return 0, 0
}

func (b *Sing) GetUserTrafficSlice(tag string, reset bool) ([]panel.UserTraffic, error) {
	return b.readTraffic(tag, reset, nil)
}

// DrainFinalTraffic ignores the periodic reporting threshold only for
// counters that are about to be removed. A nil UID set means all users.
func (b *Sing) DrainFinalTraffic(tag string, uids map[int]bool) ([]panel.UserTraffic, error) {
	return b.readTraffic(tag, true, func(uid int) bool { return uids == nil || uids[uid] })
}

func (b *Sing) readTraffic(tag string, reset bool, final func(int) bool) ([]panel.UserTraffic, error) {
	trafficSlice := make([]panel.UserTraffic, 0)
	b.users.mapLock.RLock()
	defer b.users.mapLock.RUnlock()
	if v, ok := b.hookServer.counter.Load(tag); ok {
		c := v.(*counter.TrafficCounter)
		c.Counters.Range(func(key, value interface{}) bool {
			uuid := key.(string)
			uid := b.users.uidMap[format.UserTag(tag, uuid)]
			if uid == 0 {
				c.Delete(uuid)
				return true
			}
			traffic := value.(*counter.TrafficStorage)
			var up, down int64
			if reset {
				var ok bool
				minBytes := b.nodeReportMinTrafficBytes[tag]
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
				if up+down <= b.nodeReportMinTrafficBytes[tag] {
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

type UserDeleter interface {
	DelUsers(uuid []string) error
}

// DelUsers is idempotent: a missing inbound means its users are already
// gone, so only local cleanup remains instead of an error that would
// block every retry. Local state is dropped only after the inbound
// delete succeeds, keeping traffic attribution intact on failure.
func (b *Sing) DelUsers(users []panel.UserInfo, tag string, info *panel.NodeInfo) error {
	if info == nil {
		return errors.New("del users: missing node info")
	}
	var del UserDeleter
	if i, found := b.box.Inbound().Get(tag); found && i.Type() == info.Type {
		switch info.Type {
		case "vmess":
			del = i.(*vmess.Inbound)
		case "vless":
			del = i.(*vless.Inbound)
		case "shadowsocks":
			del = i.(*shadowsocks.MultiInbound)
		case "trojan":
			del = i.(*trojan.Inbound)
		case "tuic":
			del = i.(*tuic.Inbound)
		case "hysteria":
			del = i.(*hysteria.Inbound)
		case "hysteria2":
			del = i.(*hysteria2.Inbound)
		case "anytls":
			del = i.(*anytls.Inbound)
		default:
			return errors.New("unsupported node type: " + info.Type)
		}
	}
	uuids := make([]string, len(users))
	for i := range users {
		uuids[i] = users[i].Uuid
	}
	b.users.mapLock.Lock()
	defer b.users.mapLock.Unlock()
	if del != nil {
		if err := del.DelUsers(uuids); err != nil {
			return err
		}
	}
	for i := range users {
		if v, ok := b.hookServer.counter.Load(tag); ok {
			c := v.(*counter.TrafficCounter)
			c.Delete(users[i].Uuid)
		}
		delete(b.users.uidMap, format.UserTag(tag, users[i].Uuid))
	}
	return nil
}
