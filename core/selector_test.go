package core

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/conf"
)

type fakeCore struct {
	typ       string
	protocols []string
	startErr  error
	started   bool
	closed    bool
}

func (f *fakeCore) Start() error { f.started = true; return f.startErr }
func (f *fakeCore) Close() error { f.closed = true; return nil }
func (f *fakeCore) AddNode(string, *panel.NodeInfo, *conf.Options) error {
	return nil
}
func (f *fakeCore) DelNode(string) error { return nil }
func (f *fakeCore) AddUsers(*AddUsersParams) (int, error) {
	return 0, nil
}
func (f *fakeCore) GetUserTrafficSlice(string, bool) ([]panel.UserTraffic, error) {
	return nil, nil
}
func (f *fakeCore) DelUsers([]panel.UserInfo, string, *panel.NodeInfo) error {
	return nil
}
func (f *fakeCore) Protocols() []string { return f.protocols }
func (f *fakeCore) Type() string        { return f.typ }

func registerFake(t *testing.T, typ string, made *[]*fakeCore, protocols []string) {
	t.Helper()
	RegisterCore(typ, func(c *conf.CoreConfig) (Core, error) {
		f := &fakeCore{typ: typ, protocols: protocols}
		*made = append(*made, f)
		return f, nil
	})
}

func TestSelectorAddNodeSelectionErrors(t *testing.T) {
	var made []*fakeCore
	registerFake(t, "fakehy", &made, []string{"hysteria2"})
	registerFake(t, "fakex", &made, []string{"vless"})
	sel, err := NewSelector([]conf.CoreConfig{
		{Type: "fakehy", Name: "hy"},
		{Type: "fakex", Name: "x"},
	})
	if err != nil {
		t.Fatal(err)
	}
	info := &panel.NodeInfo{Type: "vless"}

	// Unknown CoreName: names the value and lists configured cores.
	err = sel.AddNode("t1", info, &conf.Options{CoreName: "nope"})
	if err == nil || !strings.Contains(err.Error(), `"nope"`) {
		t.Fatalf("coreName err=%v", err)
	}
	// Core type not configured.
	err = sel.AddNode("t2", info, &conf.Options{Core: "sing"})
	if err == nil || !strings.Contains(err.Error(), `"sing" is not configured`) {
		t.Fatalf("core err=%v", err)
	}
	// Pinned to a core that does not support the protocol: this
	// used to reach the hysteria2 core and panic on a nil struct.
	err = sel.AddNode("t3", info, &conf.Options{CoreName: "hy"})
	if err == nil || !strings.Contains(err.Error(), "does not support") {
		t.Fatalf("mismatch err=%v", err)
	}
	err = sel.AddNode("t4", info, &conf.Options{Core: "fakehy"})
	if err == nil || !strings.Contains(err.Error(), "does not support") {
		t.Fatalf("mismatch by type err=%v", err)
	}
	// Core/CoreName conflict.
	err = sel.AddNode("t5", info, &conf.Options{Core: "fakex", CoreName: "hy"})
	if err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("conflict err=%v", err)
	}
	// Correct selection works.
	if err := sel.AddNode("t6", info, &conf.Options{CoreName: "x"}); err != nil {
		t.Fatal(err)
	}
}

func TestSelectorDuplicateNameCheckedBeforeConstruct(t *testing.T) {
	var made []*fakeCore
	registerFake(t, "fakedup", &made, []string{"vless"})
	_, err := NewSelector([]conf.CoreConfig{
		{Type: "fakedup"},
		{Type: "fakedup"},
	})
	if err == nil || !strings.Contains(err.Error(), "duplicate core name") {
		t.Fatalf("err=%v", err)
	}
	if len(made) != 1 {
		t.Fatalf("constructed %d cores, want 1 (dup check before construct)", len(made))
	}
	if !made[0].closed {
		t.Fatal("already-built core not closed on error")
	}
}

func TestSelectorStartRollback(t *testing.T) {
	good := &fakeCore{typ: "a", protocols: []string{"vless"}}
	bad := &fakeCore{typ: "b", protocols: []string{"vless"}, startErr: errors.New("bind failed")}
	sel := &Selector{
		cores: map[string]Core{"a": good, "b": bad},
		order: []coreEntry{{name: "a", core: good}, {name: "b", core: bad}},
	}
	err := sel.Start()
	if err == nil || !strings.Contains(err.Error(), `"b"`) {
		t.Fatalf("err=%v", err)
	}
	if !good.closed {
		t.Fatal("started core not rolled back")
	}
}

func TestNewCoreErrors(t *testing.T) {
	if _, err := NewCore(nil); err == nil {
		t.Fatal("empty cores accepted")
	}
	_, err := NewCore([]conf.CoreConfig{{Type: "nope"}})
	if err == nil || !strings.Contains(err.Error(), `"nope"`) {
		t.Fatalf("err=%v", err)
	}
}

// Concurrent AddNode for the same tag: exactly one wins. The
// nodes-map check alone was check-then-act; both racers passed it
// and registered in the core.
func TestSelectorConcurrentAddNodeSameTag(t *testing.T) {
	var made []*fakeCore
	registerFake(t, "fakeconc", &made, []string{"vless"})
	sel, err := NewSelector([]conf.CoreConfig{{Type: "fakeconc", Name: "c"}})
	if err != nil {
		t.Fatal(err)
	}
	info := &panel.NodeInfo{Type: "vless"}
	const n = 32
	errs := make([]error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs[i] = sel.AddNode("dup", info, &conf.Options{CoreName: "c"})
		}(i)
	}
	close(start)
	wg.Wait()
	success := 0
	for _, err := range errs {
		if err == nil {
			success++
		}
	}
	if success != 1 {
		t.Fatalf("successful AddNode=%d, want exactly 1", success)
	}
	// After DelNode the tag can be added again.
	if err := sel.DelNode("dup"); err != nil {
		t.Fatal(err)
	}
	if err := sel.AddNode("dup", info, &conf.Options{CoreName: "c"}); err != nil {
		t.Fatalf("re-add after delete: %v", err)
	}
}
