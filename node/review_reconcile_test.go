package node

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"sync/atomic"
	"testing"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/conf"
	vCore "github.com/emperorkingdom/hello-world/core"
	"github.com/emperorkingdom/hello-world/limiter"
)

// Endpoints are local fakes only. No real nodes, traffic, accounts or keys.
type reviewCore struct {
	fakeCore
	live         bool
	members      map[int]bool
	failUserOnce bool
	failNodeOnce bool
}

func (f *reviewCore) DelNode(string) error {
	f.live = false
	clear(f.members)
	return nil
}
func (f *reviewCore) AddNode(string, *panel.NodeInfo, *conf.Options) error {
	if f.failNodeOnce {
		f.failNodeOnce = false
		return errors.New("temporary apply failure")
	}
	f.live = true
	return nil
}
func (f *reviewCore) AddUsers(p *vCore.AddUsersParams) (int, error) {
	if f.failUserOnce {
		f.failUserOnce = false
		return 0, errors.New("temporary add failure")
	}
	for _, u := range p.Users {
		f.members[u.Id] = true
	}
	return len(p.Users), nil
}
func (f *reviewCore) DelUsers(users []panel.UserInfo, _ string, _ *panel.NodeInfo) error {
	for _, u := range users {
		delete(f.members, u.Id)
	}
	return nil
}

const reviewOriginal = `{"users":[{"id":7,"uuid":"demo","speed_limit":10}]}`
const reviewUpdated = `{"users":[{"id":7,"uuid":"demo","speed_limit":20}]}`
const reviewNewNode = `{"server_port":444,"tls":0,"network":"tcp","base_config":{"push_interval":60,"pull_interval":60}}`

func reviewSetup(t *testing.T, reply func(string, http.ResponseWriter, *http.Request)) (*Controller, *reviewCore) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		reply(path.Base(r.URL.Path), w, r)
	}))
	t.Cleanup(srv.Close)
	api, err := panel.New(&conf.ApiConfig{APIHost: srv.URL, NodeID: 1, NodeType: "vless", Timeout: 2})
	if err != nil {
		t.Fatal(err)
	}
	tag := t.Name()
	f := &reviewCore{live: true, members: map[int]bool{7: true}}
	c := NewController(f, api, &conf.Options{Name: tag})
	c.tag = tag
	c.info = &panel.NodeInfo{Type: "vless", Id: 1, Common: &panel.CommonNode{ServerPort: 443}}
	c.userList = []panel.UserInfo{{Id: 7, Uuid: "demo", SpeedLimit: 10}}
	c.aliveMap = map[int]int{7: 2}
	c.limiter = limiter.AddLimiter(tag, &c.LimitConfig, c.userList, c.aliveMap)
	t.Cleanup(func() { limiter.DeleteLimiter(tag) })
	return c, f
}

func TestReviewUserReconcileAfterRollback(t *testing.T) {
	var cycle atomic.Int32
	c, f := reviewSetup(t, func(ep string, w http.ResponseWriter, r *http.Request) {
		switch ep {
		case "config":
			w.WriteHeader(304)
		case "user":
			if cycle.Add(1) == 1 {
				fmt.Fprint(w, reviewUpdated)
			} else {
				fmt.Fprint(w, reviewOriginal)
			}
		case "alivelist":
			fmt.Fprint(w, `{"alive":{}}`)
		default:
			w.WriteHeader(404)
		}
	})
	f.failUserOnce = true
	for i := 0; i < 3; i++ {
		if err := c.nodeInfoMonitor(); err != nil {
			t.Fatal(err)
		}
	}
	if f.failUserOnce {
		t.Fatal("failed to exercise add")
	}
	if !f.members[7] {
		t.Errorf("after %d pulls: controller has %d, core has %d, want 1 in both", cycle.Load(), len(c.userList), len(f.members))
	}
}

func TestReviewAliveRefresh(t *testing.T) {
	for _, mode := range []string{"unchanged", "updated-limit", "reload-during-alive-error"} {
		t.Run(mode, func(t *testing.T) {
			c, _ := reviewSetup(t, func(ep string, w http.ResponseWriter, r *http.Request) {
				switch ep {
				case "config":
					if mode == "reload-during-alive-error" {
						fmt.Fprint(w, reviewNewNode)
					} else {
						w.WriteHeader(304)
					}
				case "user":
					if mode == "updated-limit" {
						fmt.Fprint(w, reviewUpdated)
					} else {
						w.WriteHeader(304)
					}
				case "alivelist":
					if mode == "reload-during-alive-error" {
						w.WriteHeader(503)
					} else {
						fmt.Fprint(w, `{"alive":{"7":3}}`)
					}
				default:
					w.WriteHeader(404)
				}
			})
			if err := c.nodeInfoMonitor(); err != nil {
				t.Fatal(err)
			}
			want := 3
			if mode == "reload-during-alive-error" {
				want = 2
			}
			if got := c.limiter.AliveList[7]; got != want {
				t.Errorf("active device count=%d, want %d", got, want)
			}
		})
	}
}

func TestReviewFailedNodeReload(t *testing.T) {
	c, f := reviewSetup(t, func(ep string, w http.ResponseWriter, r *http.Request) {
		switch ep {
		case "config":
			fmt.Fprint(w, reviewNewNode)
		case "user":
			fmt.Fprint(w, reviewOriginal)
		case "alivelist":
			fmt.Fprint(w, `{"alive":{}}`)
		default:
			w.WriteHeader(404)
		}
	})
	f.failNodeOnce = true
	if err := c.nodeInfoMonitor(); err != nil {
		t.Fatal(err)
	}
	if f.failNodeOnce {
		t.Fatal("did not attempt replacement")
	}
	if !f.live || !f.members[7] {
		t.Errorf("after first failure: live=%v members=%d, expected previous working node", f.live, len(f.members))
	}
	if err := c.nodeInfoMonitor(); err != nil {
		t.Fatal(err)
	}
	if !f.live || !f.members[7] {
		t.Fatal("did not recover on retry")
	}
	t.Log("recovered on next successful poll")
}

func TestReviewRollbackAfterUserApplyFailure(t *testing.T) {
	c, f := reviewSetup(t, func(ep string, w http.ResponseWriter, r *http.Request) { t.Errorf("unexpected request %s", ep) })
	oldInfo, oldLim := c.info, c.limiter
	next := &panel.NodeInfo{Type: "vless", Id: 1, Common: &panel.CommonNode{ServerPort: 444}}
	users := []panel.UserInfo{{Id: 8, Uuid: "other"}}
	f.failUserOnce = true
	if err := c.replaceNode(next, users, map[int]int{8: 1}); err == nil {
		t.Fatal("missing user apply failure")
	}
	current, err := limiter.GetLimiter(c.tag)
	if err != nil || current != oldLim || c.limiter != oldLim || c.info != oldInfo || len(c.userList) != 1 || c.userList[0].Id != 7 || !f.live || !f.members[7] || f.members[8] {
		t.Fatal("previous node, limiter or users not restored")
	}
	if err := c.replaceNode(next, users, map[int]int{8: 1}); err != nil {
		t.Fatal(err)
	}
	if c.info != next || !f.members[8] || f.members[7] || c.limiter == oldLim {
		t.Fatal("retry did not commit new state")
	}
}
