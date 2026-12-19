package limiter

import (
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/common/format"
	"github.com/emperorkingdom/hello-world/conf"
	"github.com/juju/ratelimit"
)

var limitLock sync.RWMutex
var limiter map[string]*Limiter

func Init() {
	limiter = map[string]*Limiter{}
}

type Limiter struct {
	DomainRules   []*regexp.Regexp
	ProtocolRules []string
	SpeedLimit    int
	UserOnlineIP  *sync.Map      // Key: TagUUID, value: {Key: Ip, value: Uid}
	OldUserOnline *sync.Map      // Key: Ip, value: Uid
	UUIDtoUID     map[string]int // Key: UUID, value: Uid
	UserLimitInfo *sync.Map      // Key: TagUUID value: UserLimitInfo
	SpeedLimiter  *sync.Map      // key: TagUUID, value: *ratelimit.Bucket
	AliveList     map[int]int    // Key: Uid, value: alive_ip
	// mu guards UUIDtoUID and AliveList (plain maps touched by the
	// monitor goroutine and connection goroutines concurrently).
	mu     sync.RWMutex
	ruleMu sync.RWMutex
}

// SetAliveList replaces the alive map. A nil map (fetch failed) keeps
// the previous data instead of clearing device-limit state.
func (l *Limiter) SetAliveList(m map[int]int) {
	if m == nil {
		return
	}
	l.mu.Lock()
	l.AliveList = m
	l.mu.Unlock()
}

func (l *Limiter) aliveCount(uid int) int {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.AliveList[uid]
}

type UserLimitInfo struct {
	UID               int
	SpeedLimit        int
	DeviceLimit       int
	DynamicSpeedLimit int
	ExpireTime        int64
	mu                sync.Mutex
}

func AddLimiter(tag string, l *conf.LimitConfig, users []panel.UserInfo, aliveList map[int]int) *Limiter {
	info := &Limiter{
		SpeedLimit:    l.SpeedLimit,
		UserOnlineIP:  new(sync.Map),
		UserLimitInfo: new(sync.Map),
		SpeedLimiter:  new(sync.Map),
		AliveList:     aliveList,
		OldUserOnline: new(sync.Map),
	}
	uuidmap := make(map[string]int)
	for i := range users {
		uuidmap[users[i].Uuid] = users[i].Id
		userLimit := &UserLimitInfo{}
		userLimit.UID = users[i].Id
		if users[i].SpeedLimit != 0 {
			userLimit.SpeedLimit = users[i].SpeedLimit
		}
		if users[i].DeviceLimit != 0 {
			userLimit.DeviceLimit = users[i].DeviceLimit
		}
		info.UserLimitInfo.Store(format.UserTag(tag, users[i].Uuid), userLimit)
	}
	info.UUIDtoUID = uuidmap
	limitLock.Lock()
	limiter[tag] = info
	limitLock.Unlock()
	return info
}

func GetLimiter(tag string) (info *Limiter, err error) {
	limitLock.RLock()
	info, ok := limiter[tag]
	limitLock.RUnlock()
	if !ok {
		return nil, errors.New("not found")
	}
	return info, nil
}

func DeleteLimiter(tag string) {
	limitLock.Lock()
	delete(limiter, tag)
	limitLock.Unlock()
}

func (l *Limiter) UpdateUser(tag string, added []panel.UserInfo, deleted []panel.UserInfo) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.UUIDtoUID == nil {
		l.UUIDtoUID = make(map[string]int)
	}
	for i := range deleted {
		l.UserLimitInfo.Delete(format.UserTag(tag, deleted[i].Uuid))
		l.UserOnlineIP.Delete(format.UserTag(tag, deleted[i].Uuid))
		l.SpeedLimiter.Delete(format.UserTag(tag, deleted[i].Uuid))
		delete(l.UUIDtoUID, deleted[i].Uuid)
		delete(l.AliveList, deleted[i].Id)
	}
	for i := range added {
		userLimit := &UserLimitInfo{
			UID: added[i].Id,
		}
		if added[i].SpeedLimit != 0 {
			userLimit.SpeedLimit = added[i].SpeedLimit
			userLimit.ExpireTime = 0
		}
		if added[i].DeviceLimit != 0 {
			userLimit.DeviceLimit = added[i].DeviceLimit
		}
		l.UserLimitInfo.Store(format.UserTag(tag, added[i].Uuid), userLimit)
		l.UUIDtoUID[added[i].Uuid] = added[i].Id
	}
}

func (l *Limiter) UpdateDynamicSpeedLimit(tag, uuid string, limit int, expire time.Time) error {
	if limit < 0 {
		limit = 0
	}
	if v, ok := l.UserLimitInfo.Load(format.UserTag(tag, uuid)); ok {
		info := v.(*UserLimitInfo)
		info.mu.Lock()
		info.DynamicSpeedLimit = limit
		info.ExpireTime = expire.Unix()
		info.mu.Unlock()
	} else {
		return errors.New("not found")
	}
	return nil
}

func (l *Limiter) CheckLimit(taguuid string, ip string, isTcp bool, countOnline bool) (Bucket *ratelimit.Bucket, Reject bool) {
	// check if ipv4 mapped ipv6
	ip = strings.TrimPrefix(ip, "::ffff:")

	// check and gen speed limit Bucket
	nodeLimit := l.SpeedLimit
	userLimit := 0
	deviceLimit := 0
	var uid int
	if v, ok := l.UserLimitInfo.Load(taguuid); ok {
		u := v.(*UserLimitInfo)
		u.mu.Lock()
		deviceLimit = u.DeviceLimit
		uid = u.UID
		expired := u.ExpireTime < time.Now().Unix() && u.ExpireTime != 0
		if expired {
			// Dynamic limit expired: clear it and fall back to the
			// static limit. (Previously the whole UserLimitInfo was
			// deleted when there was no static limit, rejecting the
			// user on every later connection until the next user
			// list change.)
			u.DynamicSpeedLimit = 0
			u.ExpireTime = 0
			userLimit = u.SpeedLimit
		} else {
			userLimit = determineSpeedLimit(u.SpeedLimit, u.DynamicSpeedLimit)
		}
		u.mu.Unlock()
	} else {
		return nil, true
	}
	if countOnline && ip != "" {
		aliveIp := l.aliveCount(uid)
		// checkNewIP applies the device limit for an IP that was
		// just added to ipMap; on reject it removes the IP again.
		checkNewIP := func(ipMap *sync.Map) (reject bool) {
			if v, loaded := l.OldUserOnline.Load(ip); loaded {
				if v.(int) == uid {
					l.OldUserOnline.Delete(ip)
				}
				return false
			}
			if deviceLimit > 0 {
				// Count this node's current IPs too: the panel
				// alive count lags, so concurrent new IPs would
				// otherwise all pass the device limit.
				local := 0
				ipMap.Range(func(_, _ interface{}) bool { local++; return true })
				if deviceLimit <= aliveIp || local > deviceLimit {
					ipMap.Delete(ip)
					return true
				}
			}
			return false
		}
		if v, ok := l.UserOnlineIP.Load(taguuid); ok {
			// User already online on this node. The common case
			// (same IP reconnecting) is one LoadOrStore hit with
			// no allocation; previously a throwaway sync.Map was
			// built for LoadOrStore on every connection.
			ipMap := v.(*sync.Map)
			if _, loaded := ipMap.LoadOrStore(ip, uid); !loaded {
				if checkNewIP(ipMap) {
					return nil, true
				}
			}
		} else {
			newipMap := new(sync.Map)
			newipMap.Store(ip, uid)
			if v, loaded := l.UserOnlineIP.LoadOrStore(taguuid, newipMap); loaded {
				// Raced with another first connection.
				ipMap := v.(*sync.Map)
				if _, loaded := ipMap.LoadOrStore(ip, uid); !loaded {
					if checkNewIP(ipMap) {
						return nil, true
					}
				}
			} else if v, ok := l.OldUserOnline.Load(ip); ok {
				if v.(int) == uid {
					l.OldUserOnline.Delete(ip)
				}
			} else if deviceLimit > 0 && deviceLimit <= aliveIp {
				l.UserOnlineIP.CompareAndDelete(taguuid, newipMap)
				return nil, true
			}
		}
	}

	// Clamp before the Mbps->bytes multiplication: an absurd
	// config/panel value overflowed int64 into a negative rate,
	// which the limit>0 check below treated as "unlimited".
	limit := int64(panel.ClampMbps(determineSpeedLimit(nodeLimit, userLimit))) * 1000000 / 8 // Byte/s
	if limit > 0 {
		if v, ok := l.SpeedLimiter.Load(taguuid); ok {
			if b, ok := v.(*ratelimit.Bucket); ok && int64(b.Rate()) == limit {
				return b, false
			}
			// Rate changed (dynamic limit applied/expired, node
			// limit edited): replace the bucket, otherwise the old
			// rate would apply forever. Live connections keep the
			// old bucket until they reconnect.
		}
		Bucket = ratelimit.NewBucketWithQuantum(time.Second, limit, limit) // Byte/s
		l.SpeedLimiter.Store(taguuid, Bucket)
		return Bucket, false
	} else {
		return nil, false
	}
}

func (l *Limiter) GetOnlineDevice() (*[]panel.OnlineUser, error) {
	var onlineUser []panel.OnlineUser
	// Clear in place instead of swapping the pointer, which raced
	// with CheckLimit reading l.OldUserOnline.
	l.OldUserOnline.Range(func(key, _ interface{}) bool {
		l.OldUserOnline.Delete(key)
		return true
	})
	l.UserOnlineIP.Range(func(key, value interface{}) bool {
		taguuid := key.(string)
		ipMap := value.(*sync.Map)
		ipMap.Range(func(key, value interface{}) bool {
			uid := value.(int)
			ip := key.(string)
			l.OldUserOnline.Store(ip, uid)
			onlineUser = append(onlineUser, panel.OnlineUser{UID: uid, IP: ip})
			return true
		})
		l.UserOnlineIP.Delete(taguuid) // Reset online device
		return true
	})

	return &onlineUser, nil
}

type UserIpList struct {
	Uid    int      `json:"Uid"`
	IpList []string `json:"Ips"`
}
