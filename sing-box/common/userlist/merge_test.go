package userlist

import (
	"math/rand"
	"slices"
	"testing"
)

func TestMergeMatchesSequentialReplacement(t *testing.T) {
	type entry struct {
		name, uuid string
		version    int
	}
	key := func(e entry) (string, string) { return e.name, e.uuid }
	r := rand.New(rand.NewSource(17))
	// Small overlapping keyspaces exercise cross-field collisions, repeated
	// IDs, and chains of replacements by alternating keys.
	for trial := 0; trial < 1000; trial++ {
		list := make([]entry, r.Intn(50))
		for i := range list {
			list[i] = entry{string(rune('a' + r.Intn(8))), string(rune('a' + r.Intn(8))), i}
		}
		k := r.Intn(len(list) + 1)
		want := slices.Clone(list[:k:k])
		for _, a := range list[k:] {
			want = slices.DeleteFunc(want, func(e entry) bool { return e.name == a.name || e.uuid == a.uuid })
			want = append(want, a)
		}
		if got := Merge(list[:k], list[k:], key); !slices.Equal(got, want) {
			t.Fatalf("trial %d: got %v want %v", trial, got, want)
		}
	}
}
