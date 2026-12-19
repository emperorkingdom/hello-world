package tuic

import (
	"io"

	"github.com/gofrs/uuid/v5"
	"github.com/sagernet/sing-box/option"
	E "github.com/sagernet/sing/common/exceptions"
	N "github.com/sagernet/sing/common/network"
)

type tuicUserEntry struct {
	id       int
	name     string
	uuid     [16]byte
	uuidStr  string
	password string
}

type userConnKey struct {
	conn io.Closer
}

// registerUserConn resolves the authenticated user id to a name and
// records the connection under that name so DelUsers can terminate it.
// uidToUuid is read here (connection path) and replaced wholesale by
// Add/DelUsers (write path); both sides hold usersMu, so the map is
// never read and written concurrently. The re-check after storing
// closes the race with a concurrent DelUsers: either the store lands
// before DelUsers' sweep (and gets closed there), or the user is
// already gone from uidToUuid and the connection is rejected here.
func (h *Inbound) registerUserConn(userID int, conn io.Closer, onClose N.CloseHandlerFunc) (string, N.CloseHandlerFunc, bool) {
	h.usersMu.RLock()
	userName, found := h.uidToUuid[userID]
	h.usersMu.RUnlock()
	if !found || userName == "" {
		return "", onClose, false
	}
	key := &userConnKey{conn: conn}
	h.userconns.Store(key, userName)
	h.usersMu.RLock()
	currentName, stillFound := h.uidToUuid[userID]
	h.usersMu.RUnlock()
	if !stillFound || currentName != userName {
		h.userconns.Delete(key)
		return "", onClose, false
	}
	return userName, N.AppendClose(onClose, func(err error) {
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
func (h *Inbound) updateServiceLocked(entries []tuicUserEntry) {
	userList := make([]int, len(entries))
	userUUIDList := make([][16]byte, len(entries))
	userPasswordList := make([]string, len(entries))
	for i, entry := range entries {
		userList[i] = entry.id
		userUUIDList[i] = entry.uuid
		userPasswordList[i] = entry.password
	}
	h.server.UpdateUsers(userList, userUUIDList, userPasswordList)
}

// commitUsersLocked publishes a fully-built entry list and rebuilds the
// id lookup map from it. Callers validate first and only commit after
// the service accepted the list, so a failed update never leaves the
// inbound state polluted.
func (h *Inbound) commitUsersLocked(entries []tuicUserEntry) {
	h.users = entries
	h.uidToUuid = make(map[int]string, len(entries))
	for _, entry := range entries {
		h.uidToUuid[entry.id] = entry.name
	}
}

func (h *Inbound) AddUsers(users []option.TUICUser, ids []int) error {
	if len(users) != len(ids) {
		return E.New("user count mismatch: ", len(users), " users, ", len(ids), " ids")
	}
	// Parse and validate every UUID before touching any state.
	newEntries := make([]tuicUserEntry, len(users))
	for i, user := range users {
		if user.UUID == "" {
			return E.New("missing uuid for user ", i)
		}
		userUUID, err := uuid.FromString(user.UUID)
		if err != nil {
			return E.Cause(err, "invalid uuid for user ", i)
		}
		name := user.Name
		if name == "" {
			name = user.UUID
		}
		newEntries[i] = tuicUserEntry{
			id:       ids[i],
			name:     name,
			uuid:     userUUID,
			uuidStr:  user.UUID,
			password: user.Password,
		}
	}
	h.usersMu.Lock()
	defer h.usersMu.Unlock()
	merged := make([]tuicUserEntry, len(h.users))
	copy(merged, h.users)
	for _, entry := range newEntries {
		// De-duplicate by name, UUID and id: re-adding an existing
		// user replaces the old entry instead of stacking duplicates.
		kept := merged[:0]
		for _, existing := range merged {
			if existing.name != entry.name && existing.uuid != entry.uuid && existing.id != entry.id {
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
	remaining := make([]tuicUserEntry, 0, len(h.users))
	deletedNames := make(map[string]struct{})
	for _, entry := range h.users {
		if _, found := toDelete[entry.name]; found {
			deletedNames[entry.name] = struct{}{}
			continue
		}
		if _, found := toDelete[entry.uuidStr]; found {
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
