package panel

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/emperorkingdom/hello-world/conf"
)

// FuzzDecodeUsersJSON feeds arbitrary panel bytes to the streaming
// user-list decoder: it must never panic or hang, whatever the panel
// (or a MITM / broken reverse proxy) returns.
func FuzzDecodeUsersJSON(f *testing.F) {
	seeds := []string{
		`{"users":[]}`,
		`{"users":null}`,
		`{"users":[{"id":1,"uuid":"a","speed_limit":-5,"device_limit":0}]}`,
		`{"data":{"users":[{"id":9223372036854775807,"uuid":""}]}}`,
		`{"message":"users","users":[{"id":1.5,"uuid":123}]}`,
		`{"users":[{"id":1e100}]}`,
		`{"users":[[[[[[[[[[]]]]]]]]]]}`,
		`{"users":[{"id":1},{"id":1},{"id":1}]}`,
		`{`,
		``,
		`[]`,
		`{"data":{"data":{"data":{"users":[]}}}}`,
		strings.Repeat(`{"data":`, 200) + `{"users":[]}` + strings.Repeat(`}`, 200),
		`{"users":[` + strings.Repeat(`{"id":1,"uuid":"x"},`, 1000) + `{"id":2}]}`,
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		users, err := decodeUsersJSON(bytes.NewReader(data))
		if err == nil && users == nil {
			t.Fatal("nil users with nil error breaks 304-vs-empty contract")
		}
	})
}

var fuzzNodeTypes = []string{
	"vmess", "vless", "shadowsocks", "trojan",
	"tuic", "anytls", "hysteria", "hysteria2",
}

// FuzzPanelResponses serves arbitrary bytes as every panel endpoint
// and runs the three pull parsers. None may panic; a successful
// GetNodeInfo must yield a sane port and clamped intervals.
func FuzzPanelResponses(f *testing.F) {
	seeds := []string{
		`{"server_port":443,"host":"h","base_config":{"push_interval":60,"pull_interval":"30"}}`,
		`{"server_port":70000}`,
		`{"server_port":-1}`,
		`{"server_port":443,"routes":[{"match":"regexp:.*","action":"block"}]}`,
		`{"server_port":443,"routes":[{"match":["main","{\"dns\":{}}"],"action":"dns"}]}`,
		`{"server_port":443,"routes":[{"match":123,"action":"block"},{"match":null,"action":"dns"}]}`,
		`{"server_port":443,"base_config":{"push_interval":1e300,"pull_interval":-5}}`,
		`{"server_port":443,"tls":2,"tls_settings":{"xver":"99999999999999999999"}}`,
		`{"alive":{"1":3,"-2":-5,"99999999999999999999":1}}`,
		`{"alive":null}`,
		`{"users":[{"id":1,"uuid":"a"}]}`,
		`null`,
		`[]`,
		``,
		strings.Repeat("[", 5000),
	}
	for _, s := range seeds {
		f.Add([]byte(s), uint8(1), uint8(0))
		f.Add([]byte(s), uint8(0), uint8(1)) // msgpack content type
	}
	f.Fuzz(func(t *testing.T, data []byte, typeIdx, ctIdx uint8) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ctIdx%2 == 1 {
				w.Header().Set("Content-Type", "application/x-msgpack")
			} else {
				w.Header().Set("Content-Type", "application/json")
			}
			_, _ = w.Write(data)
		}))
		defer srv.Close()
		c, err := New(&conf.ApiConfig{
			APIHost:  srv.URL,
			Key:      "token",
			NodeType: fuzzNodeTypes[int(typeIdx)%len(fuzzNodeTypes)],
			NodeID:   1,
		})
		if err != nil {
			t.Fatal(err)
		}
		node, err := c.GetNodeInfo()
		if err == nil && node != nil {
			if node.Common == nil {
				t.Fatal("node without Common")
			}
			if p := node.Common.ServerPort; p < 1 || p > 65535 {
				t.Fatalf("server_port %d escaped validation", p)
			}
			if node.PushInterval < MinPanelInterval || node.PushInterval > MaxPanelInterval ||
				node.PullInterval < MinPanelInterval || node.PullInterval > MaxPanelInterval {
				t.Fatalf("intervals not clamped: push=%v pull=%v",
					node.PushInterval, node.PullInterval)
			}
		}
		users, err := c.GetUserList()
		if err == nil && users == nil {
			t.Fatal("GetUserList nil users with nil error (200 response)")
		}
		alive, err := c.GetUserAlive()
		if err == nil && alive == nil {
			t.Fatal("GetUserAlive nil map with nil error")
		}
	})
}

// FuzzDecodeUsersMsgpack feeds arbitrary bytes to the manual msgpack
// decoder (including the depth pre-validation).
func FuzzDecodeUsersMsgpack(f *testing.F) {
	seeds := [][]byte{
		{0x81, 0xa5, 'u', 's', 'e', 'r', 's', 0x90},
		{0x81, 0xa5, 'u', 's', 'e', 'r', 's', 0xdd, 0xff, 0xff, 0xff, 0xff},
		{0x82, 0xa1, 'x', 0x91, 0x91, 0xc0, 0xa5, 'u', 's', 'e', 'r', 's', 0xc0},
		{0xc0},
		{},
		{0xdf, 0xff, 0xff, 0xff, 0xff},
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		users, err := decodeUsersMsgpack(bytes.NewReader(data))
		if err == nil && users == nil {
			t.Fatal("nil users with nil error")
		}
		if len(users) > maxUsers {
			t.Fatalf("%d users exceeds cap", len(users))
		}
	})
}
