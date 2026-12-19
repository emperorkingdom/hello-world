package vmess

import (
	"io"

	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common"
	N "github.com/sagernet/sing/common/network"
)

// userIdentity is the stable per-user key carried through the service
// auth context. It must never be a slice index: Add/DelUsers reorder
// h.users, so an index captured at auth time can point at another user
// (or out of range) by the time the connection is handled.
func userIdentity(user option.VMessUser) string {
	if user.Name != "" {
		return user.Name
	}
	return user.UUID
}

type userConnKey struct {
	conn io.Closer
}

// registerUserConn records an authenticated connection under its user so
// DelUsers can terminate it. Registration happens after auth (in the
// service callback) with the real user name. The existence re-check after
// storing closes the race with a concurrent DelUsers: either the store
// lands before DelUsers' sweep (and gets closed there), or the user is
// already removed from userSet and the connection is rejected here.
func (h *Inbound) registerUserConn(conn io.Closer, user string, onClose N.CloseHandlerFunc) (N.CloseHandlerFunc, bool) {
	key := &userConnKey{conn: conn}
	h.userconns.Store(key, user)
	h.usersMu.RLock()
	_, exists := h.userSet[user]
	h.usersMu.RUnlock()
	if !exists {
		h.userconns.Delete(key)
		return onClose, false
	}
	return N.AppendClose(onClose, func(err error) {
		h.userconns.Delete(key)
	}), true
}

func (h *Inbound) closeUserConns(names map[string]struct{}) {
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
func (h *Inbound) commitUsersLocked(users []option.VMessUser) {
	h.users = users
	h.userSet = make(map[string]struct{}, len(users))
	for _, user := range users {
		h.userSet[userIdentity(user)] = struct{}{}
	}
}

func (h *Inbound) updateService(users []option.VMessUser) error {
	return h.service.UpdateUsers(
		common.Map(users, userIdentity),
		common.Map(users, func(it option.VMessUser) string {
			return it.UUID
		}),
		common.Map(users, func(it option.VMessUser) int {
			return it.AlterId
		}),
	)
}

func (h *Inbound) AddUsers(users []option.VMessUser) error {
	h.usersMu.Lock()
	defer h.usersMu.Unlock()
	merged := make([]option.VMessUser, len(h.users))
	copy(merged, h.users)
	for _, user := range users {
		// De-duplicate by identity and by UUID: re-adding an existing
		// user replaces the old entry instead of stacking duplicates.
		identity := userIdentity(user)
		kept := merged[:0]
		for _, existing := range merged {
			if userIdentity(existing) != identity && existing.UUID != user.UUID {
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

func (h *Inbound) DelUsers(names []string) error {
	if len(names) == 0 {
		return nil
	}
	toDelete := make(map[string]struct{}, len(names))
	for _, name := range names {
		toDelete[name] = struct{}{}
	}
	h.usersMu.Lock()
	remaining := make([]option.VMessUser, 0, len(h.users))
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
