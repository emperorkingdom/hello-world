package node

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/common/format"
)

func TestReviewOnlineThreshold(t *testing.T) {
	for _, n := range []int64{0, 1, 199999, 200000} {
		t.Run(fmt.Sprintf("%d-bytes", n), func(t *testing.T) {
			var reported atomic.Bool
			c, f := reviewSetup(t, func(ep string, w http.ResponseWriter, r *http.Request) {
				if ep == "alive" {
					var ips map[string][]string
					if err := json.NewDecoder(r.Body).Decode(&ips); err != nil {
						t.Error(err)
					}
					reported.Store(len(ips["7"]) > 0)
				}
				fmt.Fprint(w, "{}")
			})
			c.DeviceOnlineMinTraffic = 200
			if _, rejected := c.limiter.CheckLimit(format.UserTag(c.tag, "demo"), "192.0.2.1", true, true); rejected {
				t.Fatal("fixture rejected")
			}
			// A drain with no bytes returns no row for this user.
			if n > 0 {
				f.traffic = []panel.UserTraffic{{UID: 7, Upload: n}}
			}
			if err := c.reportUserTrafficTask(); err != nil {
				t.Fatal(err)
			}
			if reported.Load() != (n >= 200000) {
				t.Errorf("traffic=%d, threshold=200000, reported=%v", n, reported.Load())
			}
		})
	}
}

// Model both a cooperating panel and an additive legacy receiver.
// Only the receiver can know if the write committed before a 502.
func TestReviewTrafficAck(t *testing.T) {
	for _, tc := range []struct {
		name              string
		committed, dedupe bool
		want              int64
	}{
		{"failed-before-commit", false, false, 120},
		{"committed-with-dedupe", true, true, 120},
		{"legacy-ambiguous-ack", true, false, 220},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var total, calls atomic.Int64
			var seen sync.Map
			var firstKey atomic.Value
			c, f := reviewSetup(t, func(ep string, w http.ResponseWriter, r *http.Request) {
				if ep != "push" {
					w.WriteHeader(404)
					return
				}
				var amount map[string][2]int64
				if err := json.NewDecoder(r.Body).Decode(&amount); err != nil {
					t.Error(err)
				}
				n := amount["7"][0] + amount["7"][1]
				key := r.Header.Get("Idempotency-Key")
				if key == "" {
					t.Error("empty batch key")
				}
				i := calls.Add(1)
				if i == 1 {
					firstKey.Store(key)
				}
				if i <= 2 && (key != firstKey.Load() || n != 100) {
					t.Error("changed original batch")
				}
				if i == 3 && (key == firstKey.Load() || n != 20) {
					t.Error("fresh bytes were not isolated")
				}
				if tc.committed || i > 1 {
					_, duplicate := seen.LoadOrStore(key, true)
					if !tc.dedupe || !duplicate {
						total.Add(n)
					}
				}
				if i == 1 {
					w.WriteHeader(502)
					return
				}
				fmt.Fprint(w, "{}")
			})
			for _, n := range []int64{100, 20} {
				f.traffic = []panel.UserTraffic{{UID: 7, Upload: n}}
				if err := c.reportUserTrafficTask(); err != nil {
					t.Fatal(err)
				}
			}
			if calls.Load() != 3 || total.Load() != tc.want {
				t.Fatalf("posts=%d total=%d want %d", calls.Load(), total.Load(), tc.want)
			}
		})
	}
}

func TestReviewFinalReportError(t *testing.T) {
	for _, code := range []int{200, 503} {
		t.Run(fmt.Sprintf("push-%d", code), func(t *testing.T) {
			var calls atomic.Int32
			c, f := reviewSetup(t, func(ep string, w http.ResponseWriter, r *http.Request) {
				if ep != "push" {
					w.WriteHeader(404)
					return
				}
				calls.Add(1)
				w.WriteHeader(code)
			})
			f.traffic = []panel.UserTraffic{{UID: 7, Upload: 42}}
			err := c.Close()
			if calls.Load() != 1 {
				t.Fatalf("final push calls=%d", calls.Load())
			}
			if code == 200 && (err != nil || c.retryTraffic != nil || len(c.pendingTraffic) > 0) {
				t.Fatalf("successful close: err=%v pending=%d", err, len(c.pendingTraffic))
			}
			if code == 503 && (err == nil || c.retryTraffic == nil || len(c.retryTraffic.Rows) != 1 || c.retryTraffic.Rows[0].Upload != 42) {
				t.Errorf("failed close lost status or batch: err=%v retry=%v", err, c.retryTraffic)
			}
		})
	}
}

func TestReviewSnapshotApplication(t *testing.T) {
	for _, complete := range []bool{true, false} {
		t.Run(fmt.Sprintf("complete-%t", complete), func(t *testing.T) {
			c, f := reviewSetup(t, func(ep string, w http.ResponseWriter, r *http.Request) {
				switch ep {
				case "config":
					w.WriteHeader(304)
				case "user":
					body := "{\"users\":[]"
					if complete {
						body += "}"
					}
					fmt.Fprint(w, body)
				case "alivelist":
					fmt.Fprint(w, "{\"alive\":{}}")
				default:
					w.WriteHeader(404)
				}
			})
			if err := c.nodeInfoMonitor(); err != nil && complete {
				t.Fatal(err)
			}
			if f.members[7] == complete {
				t.Errorf("complete=%v, controller=%d core=%d, expected member retained=%v", complete, len(c.userList), len(f.members), !complete)
			}
		})
	}
}

func TestReviewCloseCheckpoint(t *testing.T) {
	var reject atomic.Bool
	reject.Store(true)
	var first atomic.Value
	c, f := reviewSetup(t, func(ep string, w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		if reject.Load() {
			first.Store(key)
			w.WriteHeader(503)
			return
		}
		if key != first.Load() {
			t.Error("retry key changed on restart")
		}
		fmt.Fprint(w, "{}")
	})
	c.TrafficStateDir = t.TempDir()
	f.traffic = []panel.UserTraffic{{UID: 7, Upload: 42}}
	if err := c.Close(); err == nil {
		t.Fatal("silent final failure")
	}
	name := c.trafficFile()
	stat, err := os.Stat(name)
	if err != nil || stat.Mode().Perm() != 0600 {
		t.Fatalf("checkpoint permissions: %v %v", stat, err)
	}
	next := NewController(f, c.apiClient, c.Options)
	if err := next.restoreTraffic(); err != nil {
		t.Fatal(err)
	}
	if next.retryTraffic == nil || next.retryTraffic.Rows[0].Upload != 42 {
		t.Fatal("lost batch after restart")
	}
	reject.Store(false)
	if err := next.reportUserTrafficTask(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(name); !os.IsNotExist(err) {
		t.Fatal("checkpoint still present after acknowledgement")
	}
}

func TestReviewRetryNotFreshOnlineTraffic(t *testing.T) {
	var reported atomic.Bool
	c, f := reviewSetup(t, func(ep string, w http.ResponseWriter, r *http.Request) {
		if ep == "alive" {
			reported.Store(true)
		}
		fmt.Fprint(w, "{}")
	})
	c.DeviceOnlineMinTraffic = 200
	c.retryTraffic = &trafficBatch{Key: "previous", Rows: []panel.UserTraffic{{UID: 7, Upload: 210000}}}
	f.traffic = []panel.UserTraffic{{UID: 7, Upload: 1}}
	c.limiter.CheckLimit(format.UserTag(c.tag, "demo"), "192.0.2.1", true, true)
	if err := c.reportUserTrafficTask(); err != nil {
		t.Fatal(err)
	}
	if reported.Load() {
		t.Fatal("old usage counted as activity in new interval")
	}
}
