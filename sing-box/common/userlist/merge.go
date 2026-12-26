// Package userlist merges dynamic VMess and VLESS users.
package userlist

import "slices"

// Merge is equivalent to removing all matches by name OR UUID before
// appending each addition. Keep the two namespaces distinct. Even a
// superseded addition removed its own predecessors, so mark both keys
// unconditionally. Existing users never displace one another.
func Merge[T any](current, added []T, keys func(T) (string, string)) []T {
	const byName, byUUID = 1, 2
	seen := make(map[string]uint8, len(added))
	merged := make([]T, 0, len(current)+len(added))
	for i := len(added) - 1; i >= 0; i-- {
		name, id := keys(added[i])
		if seen[name]&byName == 0 && seen[id]&byUUID == 0 {
			merged = append(merged, added[i])
		}
		seen[name] |= byName
		seen[id] |= byUUID
	}
	for i := len(current) - 1; i >= 0; i-- {
		name, id := keys(current[i])
		if seen[name]&byName == 0 && seen[id]&byUUID == 0 {
			merged = append(merged, current[i])
		}
	}
	slices.Reverse(merged)
	return merged
}
