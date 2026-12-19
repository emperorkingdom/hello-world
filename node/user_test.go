package node

import (
	"testing"

	"github.com/emperorkingdom/hello-world/api/panel"
)

func TestCompareUserList(t *testing.T) {
	old := []panel.UserInfo{
		{Id: 1, Uuid: "a", SpeedLimit: 10, DeviceLimit: 2},
		{Id: 2, Uuid: "b", SpeedLimit: 0, DeviceLimit: 0},
		{Id: 3, Uuid: "c", SpeedLimit: 5, DeviceLimit: 1},
		{Id: 4, Uuid: "d", SpeedLimit: 5, DeviceLimit: 1},
	}
	new := []panel.UserInfo{
		{Id: 1, Uuid: "a", SpeedLimit: 10, DeviceLimit: 2}, // unchanged
		{Id: 2, Uuid: "b", SpeedLimit: 0, DeviceLimit: 3},  // device limit changed
		{Id: 9, Uuid: "c", SpeedLimit: 5, DeviceLimit: 1},  // uuid reassigned to new uid
		{Id: 5, Uuid: "e", SpeedLimit: 5, DeviceLimit: 1},  // brand new; d removed
	}
	deleted, added := compareUserList(old, new)
	if len(deleted) != 3 || len(added) != 3 {
		t.Fatalf("deleted=%v added=%v, want 3 each", deleted, added)
	}
	// Deleted must carry the old records (old uid/limits), added the new.
	wantDeleted := map[int]bool{2: true, 3: true, 4: true}
	for _, u := range deleted {
		if !wantDeleted[u.Id] {
			t.Fatalf("unexpected deleted %+v", u)
		}
		delete(wantDeleted, u.Id)
	}
	wantAdded := map[int]bool{2: true, 9: true, 5: true}
	for _, u := range added {
		if !wantAdded[u.Id] {
			t.Fatalf("unexpected added %+v", u)
		}
		delete(wantAdded, u.Id)
	}
	if len(wantDeleted) != 0 || len(wantAdded) != 0 {
		t.Fatalf("missing deleted %v added %v", wantDeleted, wantAdded)
	}

	deleted, added = compareUserList(old, old)
	if len(deleted) != 0 || len(added) != 0 {
		t.Fatalf("identical lists: deleted=%v added=%v", deleted, added)
	}
}

func TestMergeOnlineMaps(t *testing.T) {
	got := mergeOnlineMaps(
		map[int][]string{1: {"1.1.1.1", "2.2.2.2"}},
		map[int][]string{1: {"2.2.2.2", "3.3.3.3"}, 2: {"4.4.4.4"}},
		nil,
	)
	if len(got[1]) != 3 || len(got[2]) != 1 {
		t.Fatalf("got %v", got)
	}
	if len(mergeOnlineMaps()) != 0 {
		t.Fatal("empty merge not empty")
	}
}
