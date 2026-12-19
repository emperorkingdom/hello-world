package panel

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/vmihailenco/msgpack/v5"
)

// Regression: {"data":null} (or any non-object "data") panicked the
// process because the jsontext key token was touched after PeekKind
// had voided it. Found by FuzzDecodeUsersJSON.
func TestDecodeUsersJSONDataNonObject(t *testing.T) {
	for _, body := range []string{
		`{"data":null,"users":[{"id":1,"uuid":"a"}]}`,
		`{"data":0}`,
		`{"data":"users"}`,
		`{"data":[1,2,3],"users":[]}`,
	} {
		users, err := decodeUsersJSON(bytes.NewReader([]byte(body)))
		if strings.Contains(body, `"users"`) && !strings.Contains(body, `"data":"users"`) {
			if err != nil || users == nil {
				t.Fatalf("%s: users=%v err=%v", body, users, err)
			}
		} else if err == nil && users == nil {
			t.Fatalf("%s: nil users, nil error", body)
		}
	}
}

func msgpackClient(t *testing.T, body []byte) *Client {
	t.Helper()
	return newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-msgpack")
		_, _ = w.Write(body)
	})
}

// Regression: a 13-byte msgpack body claiming ~4 billion users made
// the library decoder try to allocate 160GB (fatal OOM). The manual
// decoder must reject it cheaply.
func TestGetUserListMsgpackHugeArrayClaim(t *testing.T) {
	body := []byte{0x81, 0xa5, 'u', 's', 'e', 'r', 's', 0xdd, 0xff, 0xff, 0xff, 0xff}
	users, err := msgpackClient(t, body).GetUserList()
	if err == nil {
		t.Fatalf("expected error, got %d users", len(users))
	}
}

// Deeply nested unknown fields must be rejected by the depth
// pre-validation instead of recursing in the library's Skip.
func TestGetUserListMsgpackDeepNest(t *testing.T) {
	depth := 100000
	body := make([]byte, 0, depth+16)
	body = append(body, 0x82, 0xa1, 'x')
	for i := 0; i < depth; i++ {
		body = append(body, 0x91)
	}
	body = append(body, 0xc0, 0xa5, 'u', 's', 'e', 'r', 's', 0x90)
	if _, err := msgpackClient(t, body).GetUserList(); err == nil {
		t.Fatal("expected depth error")
	}
}

// A msgpack reply without "users" used to decode as an empty list,
// deleting every user; it must be an error like the JSON path.
func TestGetUserListMsgpackMissingUsers(t *testing.T) {
	body, err := msgpack.Marshal(map[string]interface{}{"message": "ok"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := msgpackClient(t, body).GetUserList(); err == nil {
		t.Fatal("expected error for missing users field")
	}
}

func TestGetUserListMsgpackVariants(t *testing.T) {
	// Normal payload with an unknown field to skip.
	body, err := msgpack.Marshal(map[string]interface{}{
		"users":   []UserInfo{{Id: 1, Uuid: "a", SpeedLimit: 10}, {Id: 2, Uuid: "b"}},
		"message": "ok",
		"extra":   map[string]interface{}{"nested": []int{1, 2, 3}},
	})
	if err != nil {
		t.Fatal(err)
	}
	users, err := msgpackClient(t, body).GetUserList()
	if err != nil || len(users) != 2 || users[0].Uuid != "a" || users[0].SpeedLimit != 10 {
		t.Fatalf("users=%v err=%v", users, err)
	}
	// data wrapper.
	body, err = msgpack.Marshal(map[string]interface{}{
		"data": map[string]interface{}{"users": []UserInfo{{Id: 3, Uuid: "c"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	users, err = msgpackClient(t, body).GetUserList()
	if err != nil || len(users) != 1 || users[0].Id != 3 {
		t.Fatalf("wrapped: users=%v err=%v", users, err)
	}
	// users: null is an empty (non-nil) list.
	body = []byte{0x81, 0xa5, 'u', 's', 'e', 'r', 's', 0xc0}
	users, err = msgpackClient(t, body).GetUserList()
	if err != nil || users == nil || len(users) != 0 {
		t.Fatalf("null users: users=%v err=%v", users, err)
	}
}

func TestValidateMsgpackDepth(t *testing.T) {
	valid := [][]byte{
		{0xc0},
		{0x81, 0xa1, 'a', 0x92, 0x01, 0x02},
		{0x92, 0x01, 0x02, 0xff, 0xff}, // trailing bytes ignored
		{0xc7, 0x02, 0x01, 0xaa, 0xbb}, // ext8
		{0xd8, 0x01, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
		{0xdb, 0x00, 0x00, 0x00, 0x03, 'a', 'b', 'c'},
	}
	for _, b := range valid {
		if err := validateMsgpackDepth(b, 128); err != nil {
			t.Fatalf("%x: %v", b, err)
		}
	}
	invalid := [][]byte{
		{},
		{0xc1},
		{0x92, 0x01},                   // truncated array
		{0xdb, 0xff, 0xff, 0xff, 0xff}, // huge string claim
		{0xdd, 0xff, 0xff, 0xff, 0xff}, // huge array claim
		{0x91, 0x91, 0x91, 0xc0},       // depth 3 > limit 2 below
	}
	for i, b := range invalid {
		limit := 128
		if i == len(invalid)-1 {
			limit = 2
		}
		if err := validateMsgpackDepth(b, limit); err == nil {
			t.Fatalf("%x: expected error", b)
		}
	}
}

// An oversized node config must be rejected by the response body
// limit instead of building millions of audit rules.
func TestGetNodeInfoOversizedBody(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`{"server_port":443,"routes":[`)
	route := `{"match":"regexp:example\\.com","action":"block"},`
	for sb.Len() < 33<<20 {
		sb.WriteString(route)
	}
	sb.WriteString(`{"match":"x","action":"block"}]}`)
	body := sb.String()
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	})
	if _, err := c.GetNodeInfo(); err == nil {
		t.Fatal("expected body-too-large error")
	}
}

func TestGetUserAliveNegativeClamped(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"alive":{"1":-5,"2":3}}`))
	})
	alive, err := c.GetUserAlive()
	if err != nil {
		t.Fatal(err)
	}
	if alive[1] != 0 || alive[2] != 3 {
		t.Fatalf("alive=%v", alive)
	}
}

func TestSanitizeUsers(t *testing.T) {
	users := []UserInfo{
		{Id: 1, Uuid: "a"},
		{Id: 2, Uuid: ""},
		{Id: 3, Uuid: strings.Repeat("x", 2048)},
		{Id: 4, Uuid: "a"}, // duplicate uuid, different id
		{Id: 5, Uuid: "b"},
	}
	out := sanitizeUsers(users)
	if len(out) != 2 || out[0].Id != 1 || out[1].Id != 5 {
		t.Fatalf("out=%v", out)
	}
}
