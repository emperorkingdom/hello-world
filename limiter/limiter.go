package limiter

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/common/format"
	"github.com/emperorkingdom/hello-world/conf"
	"github.com/juju/ratelimit"
	log "github.com/sirupsen/logrus"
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
	// DeviceLimit is the node-level device cap from
	// LimitConfig.DeviceLimit (IPLimit). It was parsed and clamped
	// but never enforced, so an operator setting it believed a cap
	// existed while every user was unlimited unless the panel set
	// a per-user limit. Effective limit is the smaller non-zero of
	// node and per-user, mirroring SpeedLimit.
	DeviceLimit   int
	UserOnlineIP  *sync.Map      // Key: TagUUID, value: {Key: Ip, value: Uid}
	OldUserOnline *sync.Map      // Key: Uid|Ip, value: Uid
	UUIDtoUID     map[string]int // Key: UUID, value: Uid
	UserLimitInfo *sync.Map      // Key: TagUUID value: UserLimitInfo
	SpeedLimiter  *sync.Map      // key: TagUUID, value: *ratelimit.Bucket
	AliveList     map[int]int    // Key: Uid, value: alive_ip
	// mu guards UUIDtoUID and AliveList (plain maps touched by the
	// monitor goroutine and connection goroutines concurrently).
	mu     sync.RWMutex
	ruleMu sync.RWMutex
	// onlineMu serializes online-IP bookkeeping between CheckLimit
	// (connection goroutines), GetOnlineDevice (report drain) and
	// UpdateUser (user deletion). Without it a connection that
	// loaded the per-user IP map just before a drain/delete added
	// its IP to an orphaned map: the IP never reached online
	// reporting and did not count toward the device limit.
	// Lock order: mu -> onlineMu (UpdateUser); CheckLimit reads the
	// alive count (mu) and releases it before taking onlineMu, and
	// never takes mu while holding onlineMu.
	onlineMu sync.Mutex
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

// AliveSnapshot copies device counts without sharing a mutable map across reloads.
func (l *Limiter) AliveSnapshot() map[int]int {
	l.mu.RLock()
	defer l.mu.RUnlock()
	result := make(map[int]int, len(l.AliveList))
	for uid, n := range l.AliveList {
		result[uid] = n
	}
	return result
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
	// expireAt is the dynamic-limit deadline as a time.Time
	// (with monotonic reading when set via
	// UpdateDynamicSpeedLimit from time.Now().Add). Comparing
	// wall-clock Unix seconds meant an NTP step / manual clock
	// change expired limits early (forward jump) or extended
	// them for hours (backward jump).
	expireAt time.Time
	mu       sync.Mutex
}

// dynamicExpired reports whether the dynamic limit deadline has
// passed. Caller must hold u.mu.
func (u *UserLimitInfo) dynamicExpired(now time.Time) bool {
	if !u.expireAt.IsZero() {
		return !now.Before(u.expireAt)
	}
	return u.ExpireTime != 0 && u.ExpireTime < now.Unix()
}

func AddLimiter(tag string, l *conf.LimitConfig, users []panel.UserInfo, aliveList map[int]int) *Limiter {
	info := NewLimiter(tag, l, users, aliveList)
	RegisterLimiter(tag, info)
	return info
}

// NewLimiter prepares a replacement without publishing it to live handlers.
func NewLimiter(tag string, l *conf.LimitConfig, users []panel.UserInfo, aliveList map[int]int) *Limiter {
	if l == nil {
		l = &conf.LimitConfig{}
	}
	if l.ConnLimit > 0 {
		// ConnLimit has no enforcement path in any core (no
		// per-user live-connection accounting); say so loudly
		// instead of letting the operator believe a cap exists.
		log.WithField("tag", tag).Warnf(
			"LimitConfig.ConnLimit=%d is not supported and will be ignored", l.ConnLimit)
	}
	info := &Limiter{
		SpeedLimit:    l.SpeedLimit,
		DeviceLimit:   l.IPLimit,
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
	return info
}

func RegisterLimiter(tag string, info *Limiter) {
	limitLock.Lock()
	if limiter == nil {
		// Init() is called at startup, but a nil map here would
		// panic the whole process for a wiring mistake.
		limiter = map[string]*Limiter{}
	}
	limiter[tag] = info
	limitLock.Unlock()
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
	// onlineMu: a concurrent CheckLimit must not add an IP to the
	// per-user map being deleted here (orphaned online entry).
	// A speed/device limit change is represented as delete + add. Keep
	// device counts for retained IDs even if the alive request failed.
	retained := make(map[int]struct{}, len(added))
	for _, user := range added {
		retained[user.Id] = struct{}{}
	}
	l.onlineMu.Lock()
	for i := range deleted {
		l.UserLimitInfo.Delete(format.UserTag(tag, deleted[i].Uuid))
		l.UserOnlineIP.Delete(format.UserTag(tag, deleted[i].Uuid))
		l.SpeedLimiter.Delete(format.UserTag(tag, deleted[i].Uuid))
		delete(l.UUIDtoUID, deleted[i].Uuid)
		if _, ok := retained[deleted[i].Id]; !ok {
			delete(l.AliveList, deleted[i].Id)
		}
	}
	l.onlineMu.Unlock()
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
	taguuid := format.UserTag(tag, uuid)
	if v, ok := l.UserLimitInfo.Load(taguuid); ok {
		info := v.(*UserLimitInfo)
		info.mu.Lock()
		info.DynamicSpeedLimit = limit
		info.ExpireTime = expire.Unix()
		info.expireAt = expire
		info.mu.Unlock()
		// Drop the cached bucket: the hy2 core re-reads the bucket
		// map per traffic chunk, so deleting it makes a long-lived
		// connection recreate it at the new rate on its next chunk
		// instead of running at the old (or no) rate until a new
		// request event happens to call CheckLimit. sing/xray
		// connections keep their existing bucket object until they
		// reconnect, as before.
		l.SpeedLimiter.Delete(taguuid)
	} else {
		return errors.New("not found")
	}
	return nil
}

// SpeedLimitApplies reports whether any speed limit (node, static
// per-user, or an unexpired dynamic limit) applies to the user.
// The hy2 traffic hook uses it to decide whether a missing bucket
// must be recreated; it previously checked only node/static limits,
// so a dynamic-only limit never took effect on a long-lived hy2
// connection whose bucket had been deleted.
func (l *Limiter) SpeedLimitApplies(taguuid string) bool {
	if l.SpeedLimit > 0 {
		return true
	}
	v, ok := l.UserLimitInfo.Load(taguuid)
	if !ok {
		return false
	}
	u := v.(*UserLimitInfo)
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.SpeedLimit > 0 {
		return true
	}
	return u.DynamicSpeedLimit > 0 && !u.dynamicExpired(time.Now())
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
		expired := u.DynamicSpeedLimit > 0 && u.dynamicExpired(time.Now())
		if expired {
			// Dynamic limit expired: clear it and fall back to the
			// static limit. (Previously the whole UserLimitInfo was
			// deleted when there was no static limit, rejecting the
			// user on every later connection until the next user
			// list change.)
			u.DynamicSpeedLimit = 0
			u.ExpireTime = 0
			u.expireAt = time.Time{}
			userLimit = u.SpeedLimit
		} else {
			userLimit = determineSpeedLimit(u.SpeedLimit, u.DynamicSpeedLimit)
		}
		u.mu.Unlock()
	} else {
		return nil, true
	}
	// Node-level device cap (LimitConfig.DeviceLimit) applies like
	// the node speed limit: smaller non-zero of node and per-user.
	deviceLimit = determineSpeedLimit(l.DeviceLimit, deviceLimit)
	if countOnline && ip != "" {
		// Read the alive count before onlineMu: UpdateUser takes
		// mu -> onlineMu, so taking mu under onlineMu could
		// deadlock against it.
		aliveIp := l.aliveCount(uid)
		if l.checkOnline(taguuid, ip, uid, deviceLimit, aliveIp) {
			return nil, true
		}
	}

	// Clamp before the Mbps->bytes multiplication: an absurd
	// config/panel value overflowed int64 into a negative rate,
	// which the limit>0 check below treated as "unlimited".
	limit := int64(panel.ClampMbps(determineSpeedLimit(nodeLimit, userLimit))) * 1000000 / 8 // Byte/s
	if limit <= 0 {
		return nil, false
	}
	// One bucket per user, shared by all their connections.
	// Concurrent first connections previously each created and
	// stored their own bucket and kept using it, multiplying the
	// effective rate by the number of racing connections for
	// their whole lifetime. LoadOrStore/CAS makes every racer
	// converge on the same bucket; a rate change replaces it
	// atomically (live connections keep the old bucket object
	// until they reconnect, except hy2 which re-reads the map).
	for {
		v, ok := l.SpeedLimiter.Load(taguuid)
		if ok {
			if b, isBucket := v.(*ratelimit.Bucket); isBucket && int64(b.Rate()) == limit {
				return b, false
			}
		}
		bucket := ratelimit.NewBucketWithQuantum(time.Second, limit, limit) // Byte/s
		if !ok {
			if actual, loaded := l.SpeedLimiter.LoadOrStore(taguuid, bucket); loaded {
				if b, isBucket := actual.(*ratelimit.Bucket); isBucket && int64(b.Rate()) == limit {
					return b, false
				}
				continue // raced bucket has a stale rate; CAS it below
			}
			return bucket, false
		}
		if l.SpeedLimiter.CompareAndSwap(taguuid, v, bucket) {
			return bucket, false
		}
	}
}

// oldOnlineKey keys OldUserOnline by uid+IP. Keying by IP alone let
// two users behind one NAT address overwrite each other's entry:
// the loser then failed the device-limit re-check on reconnect
// (its previous-cycle IP was no longer recognized), and a stale
// entry for another uid short-circuited the device check entirely.
func oldOnlineKey(uid int, ip string) string {
	return strconv.Itoa(uid) + "|" + ip
}

// checkOnline records ip as online for the user and reports whether
// the connection must be rejected by the device limit. It runs
// under onlineMu so it cannot race the report drain
// (GetOnlineDevice) or user deletion (UpdateUser) into adding the
// IP to an orphaned per-user map.
func (l *Limiter) checkOnline(taguuid, ip string, uid, deviceLimit, aliveIp int) (reject bool) {
	l.onlineMu.Lock()
	defer l.onlineMu.Unlock()
	// checkNewIP applies the device limit for an IP that was just
	// added to ipMap; on reject it removes the IP again.
	checkNewIP := func(ipMap *sync.Map) (reject bool) {
		if _, loaded := l.OldUserOnline.Load(oldOnlineKey(uid, ip)); loaded {
			// This IP was already counted online last cycle; it
			// is part of the panel alive count, not a new device.
			l.OldUserOnline.Delete(oldOnlineKey(uid, ip))
			return false
		}
		if deviceLimit > 0 {
			// Count this node's current IPs too: the panel alive
			// count lags, so concurrent new IPs would otherwise
			// all pass the device limit.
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
		ipMap := v.(*sync.Map)
		if _, loaded := ipMap.LoadOrStore(ip, uid); !loaded {
			return checkNewIP(ipMap)
		}
		return false
	}
	newipMap := new(sync.Map)
	newipMap.Store(ip, uid)
	if v, loaded := l.UserOnlineIP.LoadOrStore(taguuid, newipMap); loaded {
		// Raced with another first connection (only possible via a
		// caller not holding onlineMu, e.g. a test poking the map).
		ipMap := v.(*sync.Map)
		if _, loaded := ipMap.LoadOrStore(ip, uid); !loaded {
			return checkNewIP(ipMap)
		}
		return false
	}
	if _, ok := l.OldUserOnline.Load(oldOnlineKey(uid, ip)); ok {
		l.OldUserOnline.Delete(oldOnlineKey(uid, ip))
		return false
	}
	if deviceLimit > 0 && deviceLimit <= aliveIp {
		l.UserOnlineIP.CompareAndDelete(taguuid, newipMap)
		return true
	}
	return false
}

func (l *Limiter) GetOnlineDevice() (*[]panel.OnlineUser, error) {
	var onlineUser []panel.OnlineUser
	// onlineMu: a concurrent CheckLimit must not add an IP to a
	// per-user map this drain is about to delete (the IP would be
	// lost from online reporting and device accounting), nor have
	// its OldUserOnline entry cleared/repopulated mid-check.
	l.onlineMu.Lock()
	defer l.onlineMu.Unlock()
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
			l.OldUserOnline.Store(oldOnlineKey(uid, ip), uid)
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
