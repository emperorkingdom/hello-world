package hysteria

import (
	"io"

	"github.com/sagernet/sing-box/option"
	N "github.com/sagernet/sing/common/network"
)

// hysteriaUserEntry keeps name and password together. The previous
// single userNameList mixed the two (initial users stored by name,
// AddUsers appended auth strings and the list was then pushed to the
// service as passwords), and the service carried a slice index that
// Add/DelUsers could invalidate or re-point at another user.
type hysteriaUserEntry struct {
	name     string
	password string
}

func newHysteriaUserEntry(user option.HysteriaUser) hysteriaUserEntry {
	password := user.AuthString
	if password == "" {
		password = string(user.Auth)
	}
	name := user.Name
	if name == "" {
		name = password
	}
	return hysteriaUserEntry{name: name, password: password}
}

type userConnKey struct {
	conn io.Closer
}

// registerUserConn records an authenticated connection under its user so
// DelUsers can terminate it. The existence re-check after storing closes
// the race with a concurrent DelUsers: either the store lands before
// DelUsers' sweep (and gets closed there), or the user is already
// removed from userSet and the connection is rejected here.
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

// updateServiceLocked pushes a fully-built entry list to the service.
// Caller must hold usersMu (or be in construction, before sharing).
func (h *Inbound) updateServiceLocked(entries []hysteriaUserEntry) {
	userList := make([]string, len(entries))
	userPasswordList := make([]string, len(entries))
	for i, entry := range entries {
		userList[i] = entry.name
		userPasswordList[i] = entry.password
	}
	h.service.UpdateUsers(userList, userPasswordList)
}

// commitUsersLocked publishes a fully-built entry list. Callers build
// the new list first and only commit after pushing it to the service,
// so state is never half-updated.
func (h *Inbound) commitUsersLocked(entries []hysteriaUserEntry) {
	h.users = entries
	h.userSet = make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		h.userSet[entry.name] = struct{}{}
	}
}

func (h *Inbound) AddUsers(users []option.HysteriaUser) error {
	h.usersMu.Lock()
	defer h.usersMu.Unlock()
	merged := make([]hysteriaUserEntry, len(h.users))
	copy(merged, h.users)
	for _, user := range users {
		entry := newHysteriaUserEntry(user)
		// De-duplicate by name and by password: re-adding an existing
		// user replaces the old entry instead of stacking duplicates.
		kept := merged[:0]
		for _, existing := range merged {
			if existing.name != entry.name && existing.password != entry.password {
				kept = append(kept, existing)
			}
		}
		merged = append(kept, entry)
	}
	h.updateServiceLocked(merged)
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
	remaining := make([]hysteriaUserEntry, 0, len(h.users))
	deletedNames := make(map[string]struct{})
	for _, entry := range h.users {
		if _, found := toDelete[entry.name]; found {
			deletedNames[entry.name] = struct{}{}
			continue
		}
		if _, found := toDelete[entry.password]; found {
			deletedNames[entry.name] = struct{}{}
			continue
		}
		remaining = append(remaining, entry)
	}
	h.updateServiceLocked(remaining)
	h.commitUsersLocked(remaining)
	h.usersMu.Unlock()
	h.closeUserConns(deletedNames)
	return nil
}
