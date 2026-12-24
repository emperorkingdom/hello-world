package panel

import (
	"bytes"
	"strings"
	"testing"

	"github.com/vmihailenco/msgpack/v5"
)

// GetUserList asks for MsgPack but also understands JSON when the panel
// replies with that content type. Distinguish the two decoding paths.
func TestReviewMsgpackSnapshot(t *testing.T) {
	b, err := msgpack.Marshal(UserListBody{Users: []UserInfo{{Id: 7, Uuid: "demo"}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("intact", func(t *testing.T) {
		got, err := decodeUsersMsgpack(bytes.NewReader(b))
		if err != nil || len(got) != 1 || got[0].Id != 7 {
			t.Fatalf("rows=%v err=%v", got, err)
		}
	})
	t.Run("interrupted", func(t *testing.T) {
		if _, err := decodeUsersMsgpack(bytes.NewReader(b[:len(b)-1])); err == nil {
			t.Fatal("incomplete response accepted")
		}
	})
}

func TestReviewUserSnapshotComplete(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"extra-document", `{"users":[]}{}`, false},
		{"trailing-metadata", `{"users":[],"meta":{"count":0}}`, true},
		{"valid-empty", `{"users":[]}`, true},
		{"valid-nested", `{"data":{"users":[{"id":7,"uuid":"demo"}]}}`, true},
		{"interrupted-object", `{"users":[]`, false},
		{"interrupted-nested", `{"data":{"users":[{"id":7,"uuid":"demo"}]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeUsersJSON(strings.NewReader(tc.body))
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%t, decoded=%d, error=%v", tc.valid, len(got), err)
			}
		})
	}
}
