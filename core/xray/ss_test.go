package xray

import (
	"testing"

	"github.com/emperorkingdom/hello-world/api/panel"
)

// A skipped user must not shift uid attribution for the rest.
func TestBuildSSUsersAlignment(t *testing.T) {
	users := []panel.UserInfo{
		{Id: 1, Uuid: "short"}, // too short for 2022 aes-256: skipped
		{Id: 2, Uuid: "12345678901234567890123456789012"},
		{Id: 3, Uuid: "abcdefghijklmnopqrstuvwxyz012345"},
	}
	built, infos := buildSSUsers("tag", users, "2022-blake3-aes-256-gcm", "serverkey")
	if len(built) != 2 || len(infos) != 2 {
		t.Fatalf("built=%d infos=%d", len(built), len(infos))
	}
	if infos[0].Id != 2 || infos[1].Id != 3 {
		t.Fatalf("infos=%+v, want ids 2,3", infos)
	}
}

func TestBuildSSUserUnknownCipherSkipped(t *testing.T) {
	u := buildSSUser("tag", &panel.UserInfo{Id: 1, Uuid: "x"}, "aes-256-gcm-typo", "")
	if u != nil {
		t.Fatal("unknown cipher must be skipped, not downgraded")
	}
}
