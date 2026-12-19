package node

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/conf"
	vCore "github.com/emperorkingdom/hello-world/core"
	"github.com/emperorkingdom/hello-world/limiter"
)

func nodeCfg(host, typ string, id int, name string) conf.NodeConfig {
	return conf.NodeConfig{
		ApiConfig: conf.ApiConfig{APIHost: host, NodeType: typ, NodeID: id},
		Options:   conf.Options{Name: name},
	}
}

// Duplicate detection must not be bypassable by case/trailing-slash
// spelling of the same panel node, nor by a custom Name colliding
// with another node's generated tag.
func TestNodeStartDuplicateDetection(t *testing.T) {
	n := New()
	cases := map[string][]conf.NodeConfig{
		"case type": {
			nodeCfg("http://panel.example.com", "vless", 1, ""),
			nodeCfg("http://panel.example.com", "VLESS", 1, ""),
		},
		"trailing slash": {
			nodeCfg("http://panel.example.com/", "vless", 1, ""),
			nodeCfg("http://panel.example.com", "vless", 1, ""),
		},
		"v2ray alias": {
			nodeCfg("http://panel.example.com", "v2ray", 1, ""),
			nodeCfg("http://panel.example.com", "vmess", 1, ""),
		},
		"name vs generated tag": {
			nodeCfg("http://panel.example.com", "vless", 1, ""),
			nodeCfg("http://other.example.com", "trojan", 2,
				"[http://panel.example.com]-vless:1"),
		},
		"same name": {
			nodeCfg("http://a.example.com", "vless", 1, "dup"),
			nodeCfg("http://b.example.com", "vless", 2, "dup"),
		},
	}
	for name, nodes := range cases {
		err := n.Start(nodes, nil)
		if err == nil || !strings.Contains(err.Error(), "duplicate") {
			t.Fatalf("%s: err=%v, want duplicate error", name, err)
		}
	}
	if err := n.Start(nil, nil); err == nil {
		t.Fatal("empty node list accepted")
	}
}

func TestLogThrottle(t *testing.T) {
	th := newLogThrottle(time.Minute)
	now := time.Unix(1000, 0)
	th.now = func() time.Time { return now }
	if ok, sup := th.shouldLog("k"); !ok || sup != 0 {
		t.Fatalf("first: ok=%v sup=%d", ok, sup)
	}
	for i := 0; i < 5; i++ {
		if ok, _ := th.shouldLog("k"); ok {
			t.Fatal("repeat within window logged")
		}
	}
	if ok, _ := th.shouldLog("other"); !ok {
		t.Fatal("different key suppressed")
	}
	now = now.Add(61 * time.Second)
	if ok, sup := th.shouldLog("k"); !ok || sup != 5 {
		t.Fatalf("after window: ok=%v sup=%d, want true/5", ok, sup)
	}
	var nilThrottle *logThrottle
	if ok, _ := nilThrottle.shouldLog("k"); !ok {
		t.Fatal("nil throttle must always log")
	}
}

func TestMergeTrafficOrderAndSum(t *testing.T) {
	out := mergeTraffic(
		[]panel.UserTraffic{{UID: 2, Upload: 1}, {UID: 1, Upload: 10, Download: 1}},
		[]panel.UserTraffic{{UID: 2, Upload: 4, Download: 2}},
	)
	if len(out) != 2 || out[0].UID != 2 || out[0].Upload != 5 || out[0].Download != 2 ||
		out[1].UID != 1 || out[1].Upload != 10 {
		t.Fatalf("out=%v", out)
	}
	if mergeTraffic() != nil || mergeTraffic(nil, nil) != nil {
		t.Fatal("empty merge must be nil")
	}
}

func BenchmarkMergeTraffic2750(b *testing.B) {
	pending := make([]panel.UserTraffic, 2750)
	drained := make([]panel.UserTraffic, 2750)
	for i := range pending {
		pending[i] = panel.UserTraffic{UID: i + 1, Upload: int64(i)}
		drained[i] = panel.UserTraffic{UID: i + 1, Download: int64(i)}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = mergeTraffic(pending, drained)
	}
}

func BenchmarkAccumulateDynamicTrafficFewOf2750(b *testing.B) {
	users := make([]panel.UserInfo, 2750)
	for i := range users {
		users[i] = panel.UserInfo{Id: i + 1, Uuid: fmt.Sprintf("uuid-%d", i)}
	}
	c := &Controller{
		userList: users,
		Options: &conf.Options{LimitConfig: conf.LimitConfig{
			EnableDynamicSpeedLimit: true,
			DynamicSpeedLimitConfig: &conf.DynamicSpeedLimitConfig{
				Traffic: 1 << 40, SpeedLimit: 10, ExpireTime: 60,
			},
		}},
	}
	fresh := []panel.UserTraffic{{UID: 2000, Upload: 100, Download: 100}}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c.accumulateDynamicTraffic(fresh)
	}
}

type recordingCore struct {
	fakeCore
	added   []panel.UserInfo
	deleted []panel.UserInfo
}

func (r *recordingCore) AddUsers(p *vCore.AddUsersParams) (int, error) {
	r.added = append(r.added, p.Users...)
	return len(p.Users), nil
}

func (r *recordingCore) DelUsers(users []panel.UserInfo, _ string, _ *panel.NodeInfo) error {
	r.deleted = append(r.deleted, users...)
	return nil
}

// Intermittent panel failure on the config endpoint must not block
// user sync: an expired user has to be deleted even while
// /UniProxy/config returns 500.
func TestNodeInfoMonitorSyncsUsersWhenConfigEndpointFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/config"):
			w.WriteHeader(http.StatusInternalServerError)
		case strings.HasSuffix(r.URL.Path, "/user"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"users":[{"id":2,"uuid":"new"}]}`))
		case strings.HasSuffix(r.URL.Path, "/alivelist"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"alive":{}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	client, err := panel.New(&conf.ApiConfig{
		APIHost: srv.URL, Key: "k", NodeType: "vless", NodeID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	limiter.Init()
	oldUsers := []panel.UserInfo{{Id: 1, Uuid: "expired"}}
	lim := limiter.AddLimiter("mon-tag", &conf.LimitConfig{}, oldUsers, map[int]int{})
	defer limiter.DeleteLimiter("mon-tag")
	core := &recordingCore{}
	c := &Controller{
		server:      core,
		apiClient:   client,
		tag:         "mon-tag",
		limiter:     lim,
		userList:    oldUsers,
		info:        &panel.NodeInfo{Type: "vless"},
		Options:     &conf.Options{},
		errThrottle: newLogThrottle(time.Minute),
	}
	if err := c.nodeInfoMonitor(); err != nil {
		t.Fatal(err)
	}
	if len(core.deleted) != 1 || core.deleted[0].Uuid != "expired" {
		t.Fatalf("deleted=%v, want expired user removed despite config 500", core.deleted)
	}
	if len(core.added) != 1 || core.added[0].Uuid != "new" {
		t.Fatalf("added=%v", core.added)
	}
	if len(c.userList) != 1 || c.userList[0].Id != 2 {
		t.Fatalf("userList=%v", c.userList)
	}
}
