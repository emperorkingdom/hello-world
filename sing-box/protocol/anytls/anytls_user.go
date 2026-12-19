package anytls

import (
	"io"

	anytls "github.com/anytls/sing-anytls"
	"github.com/sagernet/sing-box/option"
	N "github.com/sagernet/sing/common/network"
)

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
func (h *Inbound) commitUsersLocked(users []anytls.User) {
	h.users = users
	h.userSet = make(map[string]struct{}, len(users))
	for _, user := range users {
		h.userSet[user.Name] = struct{}{}
	}
}

func (h *Inbound) updateService(users []anytls.User) {
	h.service.UpdateUsers(users)
}

func (h *Inbound) AddUsers(newUsers []option.AnyTLSUser) error {
	users := make([]anytls.User, len(newUsers))
	for i, user := range newUsers {
		users[i] = anytls.User(user)
		if users[i].Password == "" {
			users[i].Password = users[i].Name
		}
	}
	h.usersMu.Lock()
	defer h.usersMu.Unlock()
	merged := make([]anytls.User, len(h.users))
	copy(merged, h.users)
	for _, user := range users {
		// De-duplicate by name and by password: re-adding an existing
		// user replaces the old entry instead of stacking duplicates.
		identity := user.Name
		kept := merged[:0]
		for _, existing := range merged {
			if existing.Name != identity && existing.Password != user.Password {
				kept = append(kept, existing)
			}
		}
		merged = append(kept, user)
	}
	h.updateService(merged)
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
	remaining := make([]anytls.User, 0, len(h.users))
	for _, user := range h.users {
		if _, found := toDelete[user.Name]; !found {
			remaining = append(remaining, user)
		}
	}
	h.updateService(remaining)
	h.commitUsersLocked(remaining)
	h.usersMu.Unlock()
	h.closeUserConns(toDelete)
	return nil
}
