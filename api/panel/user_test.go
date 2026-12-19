package panel

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/emperorkingdom/hello-world/conf"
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
