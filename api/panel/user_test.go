package panel

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/emperorkingdom/hello-world/conf"
	"github.com/vmihailenco/msgpack/v5"
)

func newTestClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := New(&conf.ApiConfig{
		APIHost:  srv.URL,
		Key:      "token",
		NodeType: "vless",
		NodeID:   1,
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// An empty user list (all expired) must be non-nil so the monitor
// deletes the old users; nil is reserved for 304 unchanged.
func TestGetUserListEmptyIsNonNil(t *testing.T) {
	for _, body := range []string{`{"users":[]}`, `{"users":null}`} {
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		})
		users, err := c.GetUserList()
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if users == nil || len(users) != 0 {
			t.Fatalf("%s: users=%v, want empty non-nil", body, users)
		}
	}
}

func TestGetUserList304IsNil(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	})
	users, err := c.GetUserList()
	if err != nil || users != nil {
		t.Fatalf("users=%v err=%v, want nil,nil", users, err)
	}
}

// Traffic push must not be retried automatically: the endpoint has
// no idempotency key and a retry double-counts.
func TestReportUserTrafficNoRetry(t *testing.T) {
	var attempts atomic.Int32
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("no hijacker")
			return
		}
		conn, _, err := hj.Hijack()
		if err == nil {
			conn.Close() // drop response: client sees an error
		}
	})
	err := c.ReportUserTraffic([]UserTraffic{{UID: 1, Upload: 10, Download: 20}})
	if err == nil {
		t.Fatal("expected error")
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("attempts=%d, want 1 (no automatic retry)", got)
	}
}

// ReportNodeOnlineUsers must propagate panel failures instead of
// returning nil: the caller logs "online users reported" on nil,
// which hid a panel outage during disconnect testing.
func TestReportNodeOnlineUsersErrorPropagation(t *testing.T) {
	data := map[int][]string{1: {"127.0.0.1"}}

	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	if err := c.ReportNodeOnlineUsers(&data); err == nil {
		t.Fatal("expected error on panel 500, got nil")
	}

	c = newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","message":"","data":null}`))
	})
	if err := c.ReportNodeOnlineUsers(&data); err != nil {
		t.Fatalf("expected nil on panel success, got %v", err)
	}
}

// newCountingClient returns a panel client whose server counts new
// TCP connections, to verify keep-alive reuse across requests.
func newCountingClient(t *testing.T, h http.HandlerFunc) (*Client, *atomic.Int32) {
	t.Helper()
	var conns atomic.Int32
	srv := httptest.NewUnstartedServer(h)
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	c, err := New(&conf.ApiConfig{
		APIHost:  srv.URL,
		Key:      "token",
		NodeType: "vless",
		NodeID:   1,
	})
	if err != nil {
		t.Fatal(err)
	}
	return c, &conns
}

// GetUserList streams the decode and stops at the end of the users
// array; the unread tail (trailing fields, closing brace) must be
// drained or net/http cannot reuse the connection and every pull
// pays a fresh TCP+TLS handshake. The >2KB tail exceeds the amount
// net/http slurps on Body.Close, so this fails without the drain.
func TestGetUserListConnectionReuseJSON(t *testing.T) {
	pad := strings.Repeat("x", 8192)
	body := `{"message":"users","users":[{"id":1,"uuid":"a","speed_limit":0,"device_limit":0}],"pad":"` + pad + `"}`
	c, conns := newCountingClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	})
	for i := 0; i < 3; i++ {
		users, err := c.GetUserList()
		if err != nil {
			t.Fatal(err)
		}
		if len(users) != 1 || users[0].Id != 1 {
			t.Fatalf("users=%v", users)
		}
	}
	if got := conns.Load(); got != 1 {
		t.Fatalf("connections=%d, want 1 (keep-alive reuse)", got)
	}
}

func TestGetUserListConnectionReuseMsgpack(t *testing.T) {
	payload, err := msgpack.Marshal(UserListBody{Users: []UserInfo{{Id: 2, Uuid: "b"}}})
	if err != nil {
		t.Fatal(err)
	}
	// Trailing bytes after the msgpack object must be drained too.
	payload = append(payload, []byte(strings.Repeat("y", 8192))...)
	c, conns := newCountingClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-msgpack")
		_, _ = w.Write(payload)
	})
	for i := 0; i < 3; i++ {
		users, err := c.GetUserList()
		if err != nil {
			t.Fatal(err)
		}
		if len(users) != 1 || users[0].Id != 2 {
			t.Fatalf("users=%v", users)
		}
	}
	if got := conns.Load(); got != 1 {
		t.Fatalf("connections=%d, want 1 (keep-alive reuse)", got)
	}
}

func TestGetUserListConnectionReuse304AndError(t *testing.T) {
	var calls atomic.Int32
	c, conns := newCountingClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", "v1")
			_, _ = w.Write([]byte(`{"users":[{"id":1,"uuid":"a"}]}`))
		case 2:
			if r.Header.Get("If-None-Match") != "v1" {
				t.Errorf("If-None-Match=%q, want v1", r.Header.Get("If-None-Match"))
			}
			w.WriteHeader(http.StatusNotModified)
		default:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("panel exploded " + strings.Repeat("z", 8192)))
		}
	})
	if _, err := c.GetUserList(); err != nil {
		t.Fatal(err)
	}
	users, err := c.GetUserList()
	if err != nil || users != nil {
		t.Fatalf("304: users=%v err=%v, want nil,nil", users, err)
	}
	// Error responses must surface the panel's message (the raw body
	// is not parsed by resty here) and still drain for reuse.
	for i := 0; i < 2; i++ {
		_, err := c.GetUserList()
		if err == nil || !strings.Contains(err.Error(), "panel exploded") {
			t.Fatalf("err=%v, want panel error message", err)
		}
	}
	if got := conns.Load(); got != 1 {
		t.Fatalf("connections=%d, want 1 (keep-alive reuse)", got)
	}
}

// A "users" string in an earlier field, or users wrapped in "data",
// must not break the streaming decode.
func TestGetUserListJSONShapes(t *testing.T) {
	for _, body := range []string{
		`{"message":"users","users":[{"id":1,"uuid":"a"}]}`,
		`{"data":{"users":[{"id":1,"uuid":"a"}]}}`,
		`{"meta":{"users":[9,9]},"users":[{"id":1,"uuid":"a"}]}`,
	} {
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		})
		users, err := c.GetUserList()
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if len(users) != 1 || users[0].Id != 1 {
			t.Fatalf("%s: users=%v", body, users)
		}
	}
}
