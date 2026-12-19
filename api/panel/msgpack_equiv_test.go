package panel

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/vmihailenco/msgpack/v5"
)

// The panel answers GetUserList in msgpack or JSON depending on
// what it supports; the same payload must sync the same users
// either way. These tests feed equivalent payloads through both
// decoders at production scale (2750 users) and across malformed
// boundaries, and require identical results (same users, or both
// error).

func equivUsers(n int) []map[string]interface{} {
	users := make([]map[string]interface{}, n)
	for i := range users {
		users[i] = map[string]interface{}{
			"id":           i*37 + 1,
			"uuid":         fmt.Sprintf("%08x-1234-4abc-8def-%012x", i, i*7919),
			"speed_limit":  []int{0, 1, 10, 100, 1000, -5, math.MaxInt32}[i%7],
			"device_limit": []int{0, 1, 2, 5, -1, 100}[i%6],
			"extra":        map[string]interface{}{"tags": []string{"a", "b"}, "n": i},
		}
	}
	return users
}

func TestMsgpackJSONEquivalence2750(t *testing.T) {
	payload := map[string]interface{}{
		"users":   equivUsers(2750),
		"message": "ok",
		"meta":    map[string]interface{}{"total": 2750, "nested": []interface{}{1, "x", nil, true}},
	}
	jsonBody, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	mpBody, err := msgpack.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	fromJSON, err := decodeUsersJSON(bytes.NewReader(jsonBody))
	jsonDur := time.Since(start)
	if err != nil {
		t.Fatalf("json: %v", err)
	}
	start = time.Now()
	fromMP, err := decodeUsersMsgpack(bytes.NewReader(mpBody))
	mpDur := time.Since(start)
	if err != nil {
		t.Fatalf("msgpack: %v", err)
	}
	t.Logf("2750 users: json %d bytes in %v, msgpack %d bytes in %v",
		len(jsonBody), jsonDur, len(mpBody), mpDur)
	if len(fromJSON) != 2750 || len(fromMP) != 2750 {
		t.Fatalf("counts json=%d msgpack=%d", len(fromJSON), len(fromMP))
	}
	if !reflect.DeepEqual(fromJSON, fromMP) {
		for i := range fromJSON {
			if fromJSON[i] != fromMP[i] {
				t.Fatalf("user %d differs: json=%+v msgpack=%+v", i, fromJSON[i], fromMP[i])
			}
		}
		t.Fatal("user lists differ")
	}
	// Same through the full client path (sanitize included).
	cj := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jsonBody)
	})
	cm := msgpackClient(t, mpBody)
	uj, err := cj.GetUserList()
	if err != nil {
		t.Fatal(err)
	}
	um, err := cm.GetUserList()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(uj, um) || len(uj) != 2750 {
		t.Fatalf("client path differs: json %d users, msgpack %d users", len(uj), len(um))
	}
}

func mpMarshal(t *testing.T, v interface{}) []byte {
	t.Helper()
	b, err := msgpack.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Hand-built msgpack for shapes a Go map cannot express (duplicate
// keys). fixstr/fixmap/fixarray literals.
var (
	mpUsersKey = []byte{0xa5, 'u', 's', 'e', 'r', 's'}
	mpDataKey  = []byte{0xa4, 'd', 'a', 't', 'a'}
	mpUser1    = []byte{0x82, 0xa2, 'i', 'd', 0x01, 0xa4, 'u', 'u', 'i', 'd', 0xa1, 'a'}
	mpUser2    = []byte{0x82, 0xa2, 'i', 'd', 0x02, 0xa4, 'u', 'u', 'i', 'd', 0xa1, 'b'}
)

func mpCat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func TestMsgpackJSONEquivalenceBoundaries(t *testing.T) {
	user := func(fields map[string]interface{}) map[string]interface{} {
		return map[string]interface{}{"users": []interface{}{fields}}
	}
	cases := []struct {
		name string
		json string
		mp   []byte
	}{
		{"empty", `{"users":[]}`, mpMarshal(t, map[string]interface{}{"users": []interface{}{}})},
		{"null users", `{"users":null}`, mpCat([]byte{0x81}, mpUsersKey, []byte{0xc0})},
		{"missing users", `{"message":"ok"}`, mpMarshal(t, map[string]interface{}{"message": "ok"})},
		{"empty object", `{}`, mpMarshal(t, map[string]interface{}{})},
		{"users wrong type", `{"users":{"id":1}}`, mpMarshal(t, map[string]interface{}{"users": map[string]interface{}{"id": 1}})},
		{"user null element", `{"users":[null]}`, mpMarshal(t, map[string]interface{}{"users": []interface{}{nil}})},
		{"user number element", `{"users":[123]}`, mpMarshal(t, map[string]interface{}{"users": []interface{}{123}})},
		{"user string element", `{"users":["x"]}`, mpMarshal(t, map[string]interface{}{"users": []interface{}{"x"}})},
		{"speed float integral", `{"users":[{"id":1,"uuid":"a","speed_limit":10.0}]}`,
			mpMarshal(t, user(map[string]interface{}{"id": 1, "uuid": "a", "speed_limit": 10.0}))},
		{"speed float32", `{"users":[{"id":1,"uuid":"a","speed_limit":10.0}]}`,
			mpMarshal(t, user(map[string]interface{}{"id": 1, "uuid": "a", "speed_limit": float32(10)}))},
		{"speed float frac", `{"users":[{"id":1,"uuid":"a","speed_limit":10.5}]}`,
			mpMarshal(t, user(map[string]interface{}{"id": 1, "uuid": "a", "speed_limit": 10.5}))},
		{"speed exp notation", `{"users":[{"id":1,"uuid":"a","speed_limit":1e3}]}`,
			mpMarshal(t, user(map[string]interface{}{"id": 1, "uuid": "a", "speed_limit": 1000.0}))},
		{"limits null", `{"users":[{"id":1,"uuid":"a","speed_limit":null,"device_limit":null}]}`,
			mpMarshal(t, user(map[string]interface{}{"id": 1, "uuid": "a", "speed_limit": nil, "device_limit": nil}))},
		{"id float", `{"users":[{"id":1.0,"uuid":"a"}]}`,
			mpMarshal(t, user(map[string]interface{}{"id": 1.0, "uuid": "a"}))},
		{"id null", `{"users":[{"id":null,"uuid":"a"}]}`,
			mpMarshal(t, user(map[string]interface{}{"id": nil, "uuid": "a"}))},
		{"uuid null", `{"users":[{"id":1,"uuid":null}]}`,
			mpMarshal(t, user(map[string]interface{}{"id": 1, "uuid": nil}))},
		{"uuid int", `{"users":[{"id":1,"uuid":123}]}`,
			mpMarshal(t, user(map[string]interface{}{"id": 1, "uuid": 123}))},
		{"id string", `{"users":[{"id":"1","uuid":"a"}]}`,
			mpMarshal(t, user(map[string]interface{}{"id": "1", "uuid": "a"}))},
		{"speed string", `{"users":[{"id":1,"uuid":"a","speed_limit":"10"}]}`,
			mpMarshal(t, user(map[string]interface{}{"id": 1, "uuid": "a", "speed_limit": "10"}))},
		{"speed bool", `{"users":[{"id":1,"uuid":"a","speed_limit":true}]}`,
			mpMarshal(t, user(map[string]interface{}{"id": 1, "uuid": "a", "speed_limit": true}))},
		{"negative limits", `{"users":[{"id":1,"uuid":"a","speed_limit":-5,"device_limit":-1}]}`,
			mpMarshal(t, user(map[string]interface{}{"id": 1, "uuid": "a", "speed_limit": -5, "device_limit": -1}))},
		{"large id in range", `{"users":[{"id":9007199254740993,"uuid":"a"}]}`,
			mpMarshal(t, user(map[string]interface{}{"id": int64(9007199254740993), "uuid": "a"}))},
		{"id uint64 max", `{"users":[{"id":18446744073709551615,"uuid":"a"}]}`,
			mpMarshal(t, user(map[string]interface{}{"id": uint64(math.MaxUint64), "uuid": "a"}))},
		{"speed uint64 max", `{"users":[{"id":1,"uuid":"a","speed_limit":18446744073709551615}]}`,
			mpMarshal(t, user(map[string]interface{}{"id": 1, "uuid": "a", "speed_limit": uint64(math.MaxUint64)}))},
		{"device 2^63", `{"users":[{"id":1,"uuid":"a","device_limit":9223372036854775808}]}`,
			mpMarshal(t, user(map[string]interface{}{"id": 1, "uuid": "a", "device_limit": uint64(1) << 63}))},
		{"speed int64 max", `{"users":[{"id":1,"uuid":"a","speed_limit":9223372036854775807}]}`,
			mpMarshal(t, user(map[string]interface{}{"id": 1, "uuid": "a", "speed_limit": int64(math.MaxInt64)}))},
		{"unknown nested fields", `{"users":[{"id":1,"uuid":"a","extra":{"x":[1,2]}}],"unknown":[1,{"y":2}]}`,
			mpMarshal(t, map[string]interface{}{
				"users":   []interface{}{map[string]interface{}{"id": 1, "uuid": "a", "extra": map[string]interface{}{"x": []int{1, 2}}}},
				"unknown": []interface{}{1, map[string]interface{}{"y": 2}},
			})},
		{"case sensitive keys", `{"users":[{"ID":1,"UUID":"a"}]}`,
			mpMarshal(t, user(map[string]interface{}{"ID": 1, "UUID": "a"}))},
		{"top level array", `[{"id":1}]`, []byte{0x91, 0x81, 0xa2, 'i', 'd', 0x01}},
		{"data wrapper", `{"data":{"users":[{"id":1,"uuid":"a"}]}}`,
			mpCat([]byte{0x81}, mpDataKey, []byte{0x81}, mpUsersKey, []byte{0x91}, mpUser1)},
		{"data without users then users", `{"data":{"x":1},"users":[{"id":1,"uuid":"a"}]}`,
			mpCat([]byte{0x82}, mpDataKey, []byte{0x81, 0xa1, 'x', 0x01}, mpUsersKey, []byte{0x91}, mpUser1)},
		{"duplicate users key first wins", `{"users":[{"id":1,"uuid":"a"}],"users":[{"id":2,"uuid":"b"}]}`,
			mpCat([]byte{0x82}, mpUsersKey, []byte{0x91}, mpUser1, mpUsersKey, []byte{0x91}, mpUser2)},
		{"users null then duplicate real", `{"users":null,"users":[{"id":2,"uuid":"b"}]}`,
			mpCat([]byte{0x82}, mpUsersKey, []byte{0xc0}, mpUsersKey, []byte{0x91}, mpUser2)},
		{"users then data wrapper", `{"users":[{"id":1,"uuid":"a"}],"data":{"users":[{"id":2,"uuid":"b"}]}}`,
			mpCat([]byte{0x82}, mpUsersKey, []byte{0x91}, mpUser1, mpDataKey, []byte{0x81}, mpUsersKey, []byte{0x91}, mpUser2)},
		{"duplicate field in user", `{"users":[{"id":1,"id":2,"uuid":"a"}]}`,
			mpCat([]byte{0x81}, mpUsersKey, []byte{0x91, 0x83, 0xa2, 'i', 'd', 0x01, 0xa2, 'i', 'd', 0x02, 0xa4, 'u', 'u', 'i', 'd', 0xa1, 'a'})},
		{"duplicate unknown field in user", `{"users":[{"id":1,"uuid":"a","x":1,"x":2}]}`,
			mpCat([]byte{0x81}, mpUsersKey, []byte{0x91, 0x84, 0xa2, 'i', 'd', 0x01, 0xa4, 'u', 'u', 'i', 'd', 0xa1, 'a', 0xa1, 'x', 0x01, 0xa1, 'x', 0x02})},
		{"empty body", ``, []byte{}},
		{"truncated", `{"users":[{"id":1`, mpCat([]byte{0x81}, mpUsersKey, []byte{0x91, 0x82, 0xa2, 'i', 'd'})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			uj, errJ := decodeUsersJSON(bytes.NewReader([]byte(tc.json)))
			um, errM := decodeUsersMsgpack(bytes.NewReader(tc.mp))
			if (errJ == nil) != (errM == nil) {
				t.Fatalf("json err=%v users=%v; msgpack err=%v users=%v", errJ, uj, errM, um)
			}
			if errJ == nil {
				if uj == nil || um == nil {
					t.Fatalf("nil slice: json=%v msgpack=%v", uj, um)
				}
				if !reflect.DeepEqual(uj, um) {
					t.Fatalf("json=%v msgpack=%v", uj, um)
				}
			}
		})
	}
}

// Claimed lengths that run past the buffer must be rejected by the
// depth validator itself, for every length-prefixed type. The
// ext32 case is a regression: len 0xffffffff + 1 type byte wrapped
// uint32 to a skip of 0, so a truncated ext32 passed validation
// (the real decoder then failed later with a bare EOF).
func TestValidateMsgpackDepthHugeClaims(t *testing.T) {
	invalid := map[string][]byte{
		"ext32 max":            {0xc9, 0xff, 0xff, 0xff, 0xff},
		"ext32 max-1":          {0xc9, 0xff, 0xff, 0xff, 0xfe},
		"ext32 truncated":      {0xc9, 0x00, 0x00, 0x00, 0x01, 0x01},
		"ext32 max in unknown": mpCat([]byte{0x82, 0xa1, 'x', 0xc9, 0xff, 0xff, 0xff, 0xff}, mpUsersKey, []byte{0x90}),
		"ext16 max":            {0xc8, 0xff, 0xff},
		"ext8 max":             {0xc7, 0xff},
		"bin32 max":            {0xc6, 0xff, 0xff, 0xff, 0xff},
		"str32 max":            {0xdb, 0xff, 0xff, 0xff, 0xff},
		"array32 max":          {0xdd, 0xff, 0xff, 0xff, 0xff},
		"map32 max":            {0xdf, 0xff, 0xff, 0xff, 0xff},
		"users array32 max":    mpCat([]byte{0x81}, mpUsersKey, []byte{0xdd, 0xff, 0xff, 0xff, 0xff}),
		"users over cap":       mpCat([]byte{0x81}, mpUsersKey, []byte{0xdd, 0x00, 0x10, 0x00, 0x01}), // 1048577 claimed, none present
		"user map32 max":       mpCat([]byte{0x81}, mpUsersKey, []byte{0x91, 0xdf, 0xff, 0xff, 0xff, 0xff}),
		"fixext16 truncated":   {0xd8, 0x01, 0x02},
		"str32 truncated":      {0xdb, 0x00, 0x00, 0x00, 0x05, 'a', 'b'},
	}
	for name, b := range invalid {
		if err := validateMsgpackDepth(b, maxMsgpackDepth); err == nil {
			t.Errorf("%s: validateMsgpackDepth accepted %x", name, b)
		}
		if _, err := decodeUsersMsgpack(bytes.NewReader(b)); err == nil {
			t.Errorf("%s: decodeUsersMsgpack accepted %x", name, b)
		}
	}
	// A well-formed ext value in an unknown field is skipped and
	// the user list still decodes.
	valid := mpCat([]byte{0x82, 0xa1, 'x', 0xc9, 0x00, 0x00, 0x00, 0x02, 0x01, 0xaa, 0xbb},
		mpUsersKey, []byte{0x91}, mpUser1)
	users, err := decodeUsersMsgpack(bytes.NewReader(valid))
	if err != nil || len(users) != 1 || users[0].Id != 1 {
		t.Fatalf("valid ext32 unknown field: users=%v err=%v", users, err)
	}
}

func BenchmarkDecodeUsers2750JSON(b *testing.B) {
	body, _ := json.Marshal(map[string]interface{}{"users": equivUsers(2750)})
	b.SetBytes(int64(len(body)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := decodeUsersJSON(bytes.NewReader(body)); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeUsers2750Msgpack(b *testing.B) {
	body, _ := msgpack.Marshal(map[string]interface{}{"users": equivUsers(2750)})
	b.SetBytes(int64(len(body)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := decodeUsersMsgpack(bytes.NewReader(body)); err != nil {
			b.Fatal(err)
		}
	}
}
