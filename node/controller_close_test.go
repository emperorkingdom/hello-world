package node

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/conf"
	vCore "github.com/emperorkingdom/hello-world/core"
	"github.com/emperorkingdom/hello-world/limiter"
)

// fakeCore is a minimal vCore.Core for controller tests. The first
// GetUserTrafficSlice(reset) drains the canned traffic; later calls
// return nothing, like a real core after a drain.
type fakeCore struct {
	mu      sync.Mutex
	traffic []panel.UserTraffic
	delNode atomic.Int32
}

func (f *fakeCore) Start() error { return nil }
func (f *fakeCore) Close() error { return nil }
func (f *fakeCore) AddNode(string, *panel.NodeInfo, *conf.Options) error {
	return nil
}
func (f *fakeCore) DelNode(string) error {
	f.delNode.Add(1)
	return nil
}
func (f *fakeCore) AddUsers(*vCore.AddUsersParams) (int, error) { return 0, nil }
func (f *fakeCore) DelUsers([]panel.UserInfo, string, *panel.NodeInfo) error {
	return nil
}
func (f *fakeCore) Protocols() []string { return []string{"vless"} }
func (f *fakeCore) Type() string        { return "fake" }
func (f *fakeCore) GetUserTrafficSlice(string, bool) ([]panel.UserTraffic, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.traffic
	f.traffic = nil
	return out, nil
}

// Close must wait for an in-flight traffic report and pick up its
// traffic in the final report when that report fails. Previously
// Close ran concurrently: the in-flight snapshot had already been
// removed from pendingTraffic and drained from the core, Close
// reported only what was left and deleted the node, and the failed
// report then merged its traffic back into a dead controller —
// silently lost. Also covers report single-flight and Close
// idempotence.
func TestCloseWaitsForInFlightReport(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var pushes atomic.Int32
	var mu sync.Mutex
	var bodies []map[int][]int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[int][]int64
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		if pushes.Add(1) == 1 {
			close(entered) // first (in-flight) push blocks...
			<-release
			w.WriteHeader(http.StatusInternalServerError) // ...then fails
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success"}`))
	}))
	defer srv.Close()

	apiClient, err := panel.New(&conf.ApiConfig{
		APIHost: srv.URL, Key: "token", NodeType: "vless", NodeID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	limiter.Init()
	tag := "close-race-test"
	core := &fakeCore{traffic: []panel.UserTraffic{{UID: 7, Upload: 100, Download: 200}}}
	c := &Controller{
		server:    core,
		apiClient: apiClient,
		tag:       tag,
		limiter:   limiter.AddLimiter(tag, &conf.LimitConfig{}, nil, nil),
		Options:   &conf.Options{},
	}

	reportDone := make(chan error, 1)
	go func() { reportDone <- c.reportUserTrafficTask() }()
	<-entered // report is in its network phase, snapshot taken

	// Single-flight: a second execution must skip, not overlap.
	secondDone := make(chan error, 1)
	go func() { secondDone <- c.reportUserTrafficTask() }()
	select {
	case err := <-secondDone:
		if err != nil {
			t.Fatalf("second report: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second report execution blocked instead of skipping (not single-flight)")
	}
	if got := pushes.Load(); got != 1 {
		t.Fatalf("pushes=%d while first in flight, want 1", got)
	}

	closeDone := make(chan error, 1)
	go func() { closeDone <- c.Close() }()
	// Close must not return (or delete the node) while the report
	// is still in flight.
	select {
	case err := <-closeDone:
		t.Fatalf("Close returned %v while report in flight", err)
	case <-time.After(200 * time.Millisecond):
	}
	if got := core.delNode.Load(); got != 0 {
		t.Fatalf("DelNode called %d times before in-flight report finished", got)
	}

	close(release) // in-flight push now fails with 500
	if err := <-reportDone; err != nil {
		t.Fatalf("report task: %v", err)
	}
	if err := <-closeDone; err != nil {
		t.Fatalf("Close: %v", err)
	}

	// The failed snapshot must have been re-reported by Close's
	// final report: exactly 2 pushes, both carrying uid 7's traffic.
	if got := pushes.Load(); got != 2 {
		t.Fatalf("pushes=%d, want 2 (failed in-flight + final)", got)
	}
	mu.Lock()
	defer mu.Unlock()
	for i, b := range bodies {
		if got := b[7]; len(got) != 2 || got[0] != 100 || got[1] != 200 {
			t.Fatalf("push %d body=%v, want uid7 [100 200]", i, b)
		}
	}
	if c.pendingTraffic != nil {
		t.Fatalf("pendingTraffic=%v after successful final report", c.pendingTraffic)
	}
	if got := core.delNode.Load(); got != 1 {
		t.Fatalf("DelNode=%d, want 1", got)
	}

	// Idempotent: a second Close returns nil and does not re-delete
	// or re-report.
	if err := c.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if got := core.delNode.Load(); got != 1 {
		t.Fatalf("DelNode=%d after second Close, want 1", got)
	}
	if got := pushes.Load(); got != 2 {
		t.Fatalf("pushes=%d after second Close, want 2", got)
	}
	// A report execution after Close is a no-op.
	if err := c.reportUserTrafficTask(); err != nil {
		t.Fatalf("report after Close: %v", err)
	}
	if got := pushes.Load(); got != 2 {
		t.Fatalf("pushes=%d after post-Close report, want 2", got)
	}
}
