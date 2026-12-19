package node

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/conf"
	"github.com/emperorkingdom/hello-world/limiter"
)

// The monitor fetches node config, user list and alive list
// concurrently: with a slow panel (400ms per endpoint) one cycle
// must take ~400ms, not ~1.2s sequential.
func TestMonitorParallelFetch(t *testing.T) {
	delay := 400 * time.Millisecond
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "config"):
			_, _ = w.Write([]byte(`{"host":"example.com","server_port":443,"tls":0,"network":"tcp","base_config":{"push_interval":60,"pull_interval":60}}`))
		case strings.Contains(r.URL.Path, "user"):
			_, _ = w.Write([]byte(`{"users":[{"id":1,"uuid":"u1"}]}`))
		case strings.Contains(r.URL.Path, "alivelist"):
			_, _ = w.Write([]byte(`{"alive":{"1":1}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	apiClient, err := panel.New(&conf.ApiConfig{
		APIHost: srv.URL, Key: "k", NodeType: "vless", NodeID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	limiter.Init()
	tag := "parallel-fetch-test"
	c := &Controller{
		server:    &fakeCore{},
		apiClient: apiClient,
		tag:       tag,
		limiter:   limiter.AddLimiter(tag, &conf.LimitConfig{}, nil, nil),
		Options:   &conf.Options{},
		info:      &panel.NodeInfo{Type: "vless"},
	}
	defer limiter.DeleteLimiter(tag)
	start := time.Now()
	if err := c.nodeInfoMonitor(); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	if elapsed > 900*time.Millisecond {
		t.Fatalf("monitor cycle took %v with 400ms endpoints; fetches not parallel", elapsed)
	}
	if len(c.userList) != 1 || c.userList[0].Uuid != "u1" {
		t.Fatalf("userList=%v, want [u1]", c.userList)
	}
}

// Overlapping monitor executions (task restart during a slow
// fetch) must single-flight: the second skips instead of applying
// stale data out of order.
func TestMonitorSingleFlight(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var configCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "config"):
			if configCalls.Add(1) == 1 {
				entered <- struct{}{}
				<-release
			}
			_, _ = w.Write([]byte(`{"host":"example.com","server_port":443,"tls":0,"network":"tcp"}`))
		case strings.Contains(r.URL.Path, "user"):
			_, _ = w.Write([]byte(`{"users":[]}`))
		default:
			_, _ = w.Write([]byte(`{"alive":{}}`))
		}
	}))
	defer srv.Close()
	apiClient, err := panel.New(&conf.ApiConfig{
		APIHost: srv.URL, Key: "k", NodeType: "vless", NodeID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	limiter.Init()
	tag := "monitor-singleflight-test"
	c := &Controller{
		server:    &fakeCore{},
		apiClient: apiClient,
		tag:       tag,
		limiter:   limiter.AddLimiter(tag, &conf.LimitConfig{}, nil, nil),
		Options:   &conf.Options{},
		info:      &panel.NodeInfo{Type: "vless"},
	}
	defer limiter.DeleteLimiter(tag)

	done := make(chan error, 1)
	go func() { done <- c.nodeInfoMonitor() }()
	<-entered
	// Second execution must return immediately (skipped).
	second := make(chan error, 1)
	go func() { second <- c.nodeInfoMonitor() }()
	select {
	case err := <-second:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second monitor blocked instead of skipping")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := configCalls.Load(); got != 1 {
		t.Fatalf("config fetched %d times, want 1 (second execution skipped)", got)
	}
}

func TestPruneAliveMap(t *testing.T) {
	users := []panel.UserInfo{{Id: 1, Uuid: "u1"}, {Id: 2, Uuid: "u2"}}
	// Small map: returned untouched.
	small := map[int]int{1: 1, 999: 5}
	if got := pruneAliveMap(small, users); len(got) != 2 {
		t.Fatalf("small alive pruned: %v", got)
	}
	// Huge map of unknown uids: pruned to known users.
	big := make(map[int]int, 100000)
	for i := 0; i < 100000; i++ {
		big[1000+i] = 1
	}
	big[1] = 3
	big[2] = 4
	got := pruneAliveMap(big, users)
	if len(got) != 2 || got[1] != 3 || got[2] != 4 {
		t.Fatalf("pruned alive=%v, want only uid 1,2", got)
	}
	if pruneAliveMap(nil, users) != nil {
		t.Fatal("nil alive must stay nil (fetch-failed marker)")
	}
}

func TestMergeOnlineMapsCaps(t *testing.T) {
	// Per-user cap.
	m := map[int][]string{1: make([]string, 0, maxPendingOnlineIPsPerUser+100)}
	for i := 0; i < maxPendingOnlineIPsPerUser+100; i++ {
		m[1] = append(m[1], fmt.Sprintf("10.%d.%d.%d", i>>16&0xff, i>>8&0xff, i&0xff))
	}
	out := mergeOnlineMaps(m)
	if len(out[1]) != maxPendingOnlineIPsPerUser {
		t.Fatalf("per-user IPs=%d, want cap %d", len(out[1]), maxPendingOnlineIPsPerUser)
	}
	// Dedup still works under the cap.
	out = mergeOnlineMaps(
		map[int][]string{1: {"1.1.1.1", "2.2.2.2"}},
		map[int][]string{1: {"2.2.2.2", "3.3.3.3"}},
	)
	if len(out[1]) != 3 {
		t.Fatalf("dedup union=%v, want 3 IPs", out[1])
	}
}

// A drastic user-set change (all users replaced) diffs correctly.
func TestCompareUserListDrasticChange(t *testing.T) {
	old := make([]panel.UserInfo, 5000)
	for i := range old {
		old[i] = panel.UserInfo{Id: i + 1, Uuid: fmt.Sprintf("old-%d", i)}
	}
	newList := make([]panel.UserInfo, 5000)
	for i := range newList {
		newList[i] = panel.UserInfo{Id: i + 1, Uuid: fmt.Sprintf("new-%d", i)}
	}
	deleted, added := compareUserList(old, newList)
	if len(deleted) != 5000 || len(added) != 5000 {
		t.Fatalf("deleted=%d added=%d, want 5000/5000", len(deleted), len(added))
	}
	deleted, added = compareUserList(old, nil)
	if len(deleted) != 5000 || len(added) != 0 {
		t.Fatalf("to-empty deleted=%d added=%d", len(deleted), len(added))
	}
	deleted, added = compareUserList(nil, newList)
	if len(deleted) != 0 || len(added) != 5000 {
		t.Fatalf("from-empty deleted=%d added=%d", len(deleted), len(added))
	}
}
