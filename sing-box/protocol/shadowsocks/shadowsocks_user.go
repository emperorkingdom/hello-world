package shadowsocks

import (
	"io"

	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common"
	E "github.com/sagernet/sing/common/exceptions"
)

// userIdentity is the stable per-user key carried through the service
// auth context. It must never be a slice index: Add/DelUsers reorder
// h.users, so an index captured at auth time can point at another user
// (or out of range) by the time the connection is handled.
func userIdentity(user option.ShadowsocksUser) string {
	if user.Name != "" {
		return user.Name
	}
	return user.Password
}

type userConnKey struct {
	conn io.Closer
}

// registerUserConn records an authenticated connection under its user so
// DelUsers can terminate it. The existence re-check after storing closes
// the race with a concurrent DelUsers: either the store lands before
// DelUsers' sweep (and gets closed there), or the user is already removed
// from userSet and the connection is rejected here. The caller deletes
// the returned key when the connection ends.
func (h *MultiInbound) registerUserConn(conn io.Closer, user string) (*userConnKey, bool) {
	key := &userConnKey{conn: conn}
	h.userconns.Store(key, user)
	h.usersMu.RLock()
	_, exists := h.userSet[user]
	h.usersMu.RUnlock()
	if !exists {
		h.userconns.Delete(key)
		return nil, false
	}
	return key, true
}

func (h *MultiInbound) closeUserConns(names map[string]struct{}) {
	h.userconns.Range(func(key, value interface{}) bool {
		if _, found := names[value.(string)]; found {
			key.(*userConnKey).conn.Close()
			h.userconns.Delete(key)
		}
		return true
	})
}

// commitUsersLocked publishes a fully-built user list. Callers build and
// validate the new list first and only commit after the service accepted
// it, so a failed update never leaves h.users polluted.
func (h *MultiInbound) commitUsersLocked(users []option.ShadowsocksUser) {
	h.users = users
	h.userSet = make(map[string]struct{}, len(users))
	for _, user := range users {
		h.userSet[userIdentity(user)] = struct{}{}
	}
}

func (h *MultiInbound) updateService(users []option.ShadowsocksUser) error {
	return h.service.UpdateUsersWithPasswords(
		common.Map(users, func(user option.ShadowsocksUser) multiUser {
			return multiUser{name: userIdentity(user)}
		}),
		common.Map(users, func(it option.ShadowsocksUser) string {
			return it.Password
		}),
	)
}

var errUserCountMismatch = E.New("user count mismatch")

func (h *MultiInbound) AddUsers(users []option.ShadowsocksUser) error {
	h.usersMu.Lock()
	defer h.usersMu.Unlock()
	merged := make([]option.ShadowsocksUser, len(h.users))
	copy(merged, h.users)
	for _, user := range users {
		// De-duplicate by identity and by password: re-adding an existing
		// user replaces the old entry instead of stacking duplicates.
		identity := userIdentity(user)
		kept := merged[:0]
		for _, existing := range merged {
			if userIdentity(existing) != identity && existing.Password != user.Password {
				kept = append(kept, existing)
			}
		}
		merged = append(kept, user)
	}
	if err := h.updateService(merged); err != nil {
		return err
	}
	h.commitUsersLocked(merged)
	return nil
}

func (h *MultiInbound) DelUsers(names []string) error {
	if len(names) == 0 {
		return nil
	}
	toDelete := make(map[string]struct{}, len(names))
	for _, name := range names {
		toDelete[name] = struct{}{}
	}
	h.usersMu.Lock()
	remaining := make([]option.ShadowsocksUser, 0, len(h.users))
	for _, user := range h.users {
		if _, found := toDelete[userIdentity(user)]; !found {
			remaining = append(remaining, user)
		}
	}
	if err := h.updateService(remaining); err != nil {
		h.usersMu.Unlock()
		return err
	}
	h.commitUsersLocked(remaining)
	h.usersMu.Unlock()
	h.closeUserConns(toDelete)
	return nil
}
