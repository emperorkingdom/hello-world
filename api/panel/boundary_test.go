package panel

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emperorkingdom/hello-world/conf"
	"github.com/vmihailenco/msgpack/v5"
)

const vlessNodeBody = `{"host":"example.com","server_port":443,"tls":0,"network":"tcp","base_config":{"push_interval":60,"pull_interval":60}}`

// A panel that rotates its ETag on every response (timestamp-based)
// with an unchanged body must have the new etag adopted, or every
// poll re-downloads the full config forever.
func TestGetNodeInfoEtagRotationSameBody(t *testing.T) {
	var calls atomic.Int32
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		etag := fmt.Sprintf(`"v%d"`, n)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(vlessNodeBody))
	})
	node, err := c.GetNodeInfo()
	if err != nil || node == nil {
		t.Fatalf("first fetch: node=%v err=%v", node, err)
	}
	// Second fetch: etag rotated, body identical -> nil,nil and the
	// stored etag must now be v2.
	node, err = c.GetNodeInfo()
	if err != nil || node != nil {
		t.Fatalf("second fetch: node=%v err=%v, want nil,nil", node, err)
	}
	if got := c.getNodeEtag(); got != `"v2"` {
		t.Fatalf("stored etag=%q, want %q (rotation not adopted)", got, `"v2"`)
	}
}

// Non-2xx/non-304 statuses (301 without Location, panel 500) must
// be clear status errors, not decode failures.
func TestGetNodeInfoBadStatus(t *testing.T) {
	for _, code := range []int{301, 500, 403} {
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write([]byte("nope\nforged log line token=secret123"))
		})
		_, err := c.GetNodeInfo()
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("status %d", code)) {
			t.Fatalf("code %d: err=%v", code, err)
		}
		if strings.Contains(err.Error(), "secret123") || strings.Contains(err.Error(), "\n") {
			t.Fatalf("code %d: error leaks token/newline: %q", code, err)
		}
	}
}

// Media types are case-insensitive.
func TestGetUserListMsgpackContentTypeCase(t *testing.T) {
	body, err := msgpack.Marshal(map[string]interface{}{
		"users": []map[string]interface{}{{"id": 1, "uuid": "u1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "Application/X-Msgpack; charset=binary")
		_, _ = w.Write(body)
	})
	users, err := c.GetUserList()
	if err != nil || len(users) != 1 || users[0].Id != 1 {
		t.Fatalf("users=%v err=%v", users, err)
	}
}

func TestSanitizeUsersBoundaries(t *testing.T) {
	in := []UserInfo{
		{Id: 1, Uuid: "a", SpeedLimit: -5, DeviceLimit: -1},
		{Id: 0, Uuid: "zero"},
		{Id: -3, Uuid: "neg"},
		{Id: 1, Uuid: "dup-id"}, // duplicate id, other uuid
		{Id: 2, Uuid: "a"},      // duplicate uuid
		{Id: 3, Uuid: "c", SpeedLimit: math.MaxInt32, DeviceLimit: math.MaxInt32},
	}
	out := sanitizeUsers(append([]UserInfo(nil), in...))
	if len(out) != 2 {
		t.Fatalf("out=%v, want 2 rows", out)
	}
	if out[0].SpeedLimit != 0 || out[0].DeviceLimit != 0 {
		t.Fatalf("negative limits not clamped: %+v", out[0])
	}
	if out[1].SpeedLimit != MaxMbps || out[1].DeviceLimit != maxDeviceLimit {
		t.Fatalf("huge limits not clamped: %+v", out[1])
	}
}

func TestGetUserAliveClamps(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"alive":{"1":3,"2":-5,"0":9,"-1":9,"3":999999999}}`))
	})
	alive, err := c.GetUserAlive()
	if err != nil {
		t.Fatal(err)
	}
	if len(alive) != 3 || alive[1] != 3 || alive[2] != 0 || alive[3] != maxDeviceLimit {
		t.Fatalf("alive=%v", alive)
	}
}

func TestMarshalUserTraffic(t *testing.T) {
	body := marshalUserTraffic([]UserTraffic{
		{UID: 1, Upload: 10, Download: 20},
		{UID: 1, Upload: 5, Download: -100}, // accumulate, clamp negative
		{UID: 0, Upload: 999, Download: 999},
		{UID: -2, Upload: 1, Download: 1},
		{UID: 2, Upload: math.MaxInt64, Download: 1},
		{UID: 2, Upload: 100, Download: 1}, // saturate, not wrap
	})
	var got map[string][2]int64
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("invalid JSON %s: %v", body, err)
	}
	if got["1"] != [2]int64{15, 20} {
		t.Fatalf("uid1=%v body=%s", got["1"], body)
	}
	if got["2"] != [2]int64{math.MaxInt64, 2} {
		t.Fatalf("uid2=%v body=%s", got["2"], body)
	}
	if len(got) != 2 {
		t.Fatalf("got=%v body=%s", got, body)
	}
	if string(marshalUserTraffic(nil)) != "{}" {
		t.Fatal("empty traffic must marshal to {}")
	}
}

// The hand-built payload must reach the panel as JSON with the
// right content type through resty.
func TestReportUserTrafficBody(t *testing.T) {
	var gotBody, gotCT string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 4096)
		n, _ := r.Body.Read(buf)
		gotBody = string(buf[:n])
		gotCT = r.Header.Get("Content-Type")
		_, _ = w.Write([]byte(`{"status":"success"}`))
	})
	if err := c.ReportUserTraffic([]UserTraffic{{UID: 7, Upload: 1, Download: 2}}); err != nil {
		t.Fatal(err)
	}
	if gotBody != `{"7":[1,2]}` {
		t.Fatalf("body=%q", gotBody)
	}
	if !strings.Contains(gotCT, "application/json") {
		t.Fatalf("content-type=%q", gotCT)
	}
}

func TestPanelNewHostValidation(t *testing.T) {
	base := conf.ApiConfig{Key: "k", NodeType: "vless", NodeID: 1}
	for _, host := range []string{
		"https://user:pass@panel.example.com",
		"https://panel.example.com?token=abc",
		"https://panel.example.com#frag",
		"panel.example.com",
		"",
	} {
		cfg := base
		cfg.APIHost = host
		if _, err := New(&cfg); err == nil {
			t.Fatalf("ApiHost %q accepted", host)
		}
	}
	cfg := base
	cfg.APIHost = " https://panel.example.com/ "
	cfg.NodeType = " VLESS "
	c, err := New(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	if c.APIHost != "https://panel.example.com" || c.NodeType != "vless" {
		t.Fatalf("host=%q type=%q", c.APIHost, c.NodeType)
	}
}

func BenchmarkMarshalUserTraffic2750(b *testing.B) {
	traffic := make([]UserTraffic, 2750)
	for i := range traffic {
		traffic[i] = UserTraffic{UID: i + 1, Upload: int64(i * 1000), Download: int64(i * 2000)}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = marshalUserTraffic(traffic)
	}
}

// Old implementation for comparison: map[int][]int64 + encoding/json.
func BenchmarkMarshalUserTraffic2750Old(b *testing.B) {
	traffic := make([]UserTraffic, 2750)
	for i := range traffic {
		traffic[i] = UserTraffic{UID: i + 1, Upload: int64(i * 1000), Download: int64(i * 2000)}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		data := make(map[int][]int64, len(traffic))
		for j := range traffic {
			if e, ok := data[traffic[j].UID]; ok {
				e[0] += traffic[j].Upload
				e[1] += traffic[j].Download
			} else {
				data[traffic[j].UID] = []int64{traffic[j].Upload, traffic[j].Download}
			}
		}
		_, _ = json.Marshal(data)
	}
}

// A slow panel must fail within the configured timeout (the next
// pull cycle is the retry), not hang the monitor goroutine.
func TestGetNodeInfoSlowPanelTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(3 * time.Second)
		_, _ = w.Write([]byte(vlessNodeBody))
	}))
	defer srv.Close()
	c, err := New(&conf.ApiConfig{
		APIHost: srv.URL, Key: "k", NodeType: "vless", NodeID: 1, Timeout: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := c.GetNodeInfo(); err == nil {
		t.Fatal("expected timeout error")
	}
	if elapsed := time.Since(start); elapsed > 2500*time.Millisecond {
		t.Fatalf("took %v, want ~1s timeout", elapsed)
	}
}

// An unknown tls/security value must fail the sync instead of
// silently serving plaintext (cores treat unknown as no TLS).
func TestGetNodeInfoInvalidSecurity(t *testing.T) {
	for _, tls := range []string{"3", "-1", "99"} {
		body := `{"host":"example.com","server_port":443,"tls":` + tls + `,"network":"tcp"}`
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		})
		if _, err := c.GetNodeInfo(); err == nil ||
			!strings.Contains(err.Error(), "invalid tls/security") {
			t.Fatalf("tls=%s: err=%v, want invalid security rejection", tls, err)
		}
	}
	// Valid values still pass.
	for _, tls := range []string{"0", "1", "2"} {
		body := `{"host":"example.com","server_port":443,"tls":` + tls + `,"network":"tcp"}`
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		})
		node, err := c.GetNodeInfo()
		if err != nil || node == nil {
			t.Fatalf("tls=%s: node=%v err=%v", tls, node, err)
		}
	}
}

// A routes array far beyond the audit/DNS caps must be rejected
// whole (old node keeps running), not scanned/logged entry by entry.
func TestGetNodeInfoTooManyRoutes(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`{"host":"example.com","server_port":443,"tls":0,"network":"tcp","routes":[`)
	for i := 0; i < maxRoutes+1; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		sb.WriteString(`{"match":"x.com","action":"bogus","action_value":""}`)
	}
	sb.WriteString(`]}`)
	body := sb.String()
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	})
	if _, err := c.GetNodeInfo(); err == nil ||
		!strings.Contains(err.Error(), "too many routes") {
		t.Fatalf("err=%v, want too many routes", err)
	}
}

// An absurd action_value (DNS address field) is rejected.
func TestGetNodeInfoActionValueTooLong(t *testing.T) {
	body := `{"host":"example.com","server_port":443,"tls":0,"network":"tcp","routes":[` +
		`{"match":"x.com","action":"dns","action_value":"` +
		strings.Repeat("a", maxActionValueLen+1) + `"}]}`
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	})
	if _, err := c.GetNodeInfo(); err == nil ||
		!strings.Contains(err.Error(), "action_value too long") {
		t.Fatalf("err=%v, want action_value rejection", err)
	}
}

func TestSanitizeDropsReferences(t *testing.T) {
	rows := []UserInfo{{Id: 1, Uuid: "kept"}, {Id: 1, Uuid: "duplicate"}}
	if got := sanitizeUsers(rows); len(got) != 1 || rows[1].Uuid != "" {
		t.Fatal("discarded UUID retained")
	}
	rows = make([]UserInfo, 1000)
	if got := sanitizeUsers(rows); got == nil || cap(got) != 0 {
		t.Fatal("unexpected nil or retained backing array")
	}
}

func TestFetchUserAliveDoesNotRetainPanelMap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"alive":{"7":2}}`))
	}))
	defer srv.Close()
	c, err := New(&conf.ApiConfig{APIHost: srv.URL, Key: "mock", NodeType: "vless", NodeID: 1})
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.FetchUserAlive()
	if err != nil || got[7] != 2 || c.AliveMap.Alive != nil {
		t.Fatal("fetch retained response", err)
	}
	if _, err = c.GetUserAlive(); err != nil || c.AliveMap.Alive[7] != 2 {
		t.Fatal("legacy getter lost snapshot", err)
	}
}
