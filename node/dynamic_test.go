package node

import (
	"testing"
	"time"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/common/format"
	"github.com/emperorkingdom/hello-world/conf"
	"github.com/emperorkingdom/hello-world/limiter"
)

func dynamicController(cfg *conf.DynamicSpeedLimitConfig) *Controller {
	return &Controller{
		tag: "tag",
		Options: &conf.Options{
			LimitConfig: conf.LimitConfig{
				EnableDynamicSpeedLimit: true,
				DynamicSpeedLimitConfig: cfg,
			},
		},
		userList: []panel.UserInfo{
			{Id: 1, Uuid: "u1"},
			{Id: 2, Uuid: "u2"},
		},
	}
}

func TestDynamicSpeedLimitInterval(t *testing.T) {
	base := func() *conf.DynamicSpeedLimitConfig {
		return &conf.DynamicSpeedLimitConfig{Periodic: 60, Traffic: 1000, SpeedLimit: 1, ExpireTime: 10}
	}
	if _, ok := dynamicSpeedLimitInterval(nil); ok {
		t.Fatal("nil config accepted")
	}
	for _, mutate := range []func(*conf.DynamicSpeedLimitConfig){
		func(c *conf.DynamicSpeedLimitConfig) { c.Traffic = 0 },
		func(c *conf.DynamicSpeedLimitConfig) { c.Traffic = -1 },
		func(c *conf.DynamicSpeedLimitConfig) { c.SpeedLimit = 0 },
		func(c *conf.DynamicSpeedLimitConfig) { c.ExpireTime = 0 },
	} {
		cfg := base()
		mutate(cfg)
		if _, ok := dynamicSpeedLimitInterval(cfg); ok {
			t.Fatalf("invalid config accepted: %+v", cfg)
		}
	}
	cases := []struct {
		periodic int
		want     time.Duration
	}{
		{0, time.Minute},
		{-5, time.Minute},
		{1, 5 * time.Second},
		{60, time.Minute},
		{1 << 40, 24 * time.Hour},
	}
	for _, tc := range cases {
		cfg := base()
		cfg.Periodic = tc.periodic
		got, ok := dynamicSpeedLimitInterval(cfg)
		if !ok || got != tc.want {
			t.Errorf("Periodic=%d: got %v ok=%v, want %v", tc.periodic, got, ok, tc.want)
		}
	}
	if got := dynamicExpireDuration(1 << 40); got != 30*24*time.Hour {
		t.Errorf("expire overflow: got %v", got)
	}
	if got := dynamicExpireDuration(0); got != 0 {
		t.Errorf("expire 0: got %v", got)
	}
}

func TestAccumulateDynamicTraffic(t *testing.T) {
	cfg := &conf.DynamicSpeedLimitConfig{Periodic: 60, Traffic: 1000, SpeedLimit: 1, ExpireTime: 10}
	c := dynamicController(cfg)
	c.accumulateDynamicTraffic([]panel.UserTraffic{
		{UID: 1, Upload: 100, Download: 200},
		{UID: 2, Upload: 50, Download: 0},
		{UID: 99, Upload: 10000, Download: 0}, // unknown user: skipped
		{UID: 1, Upload: -5, Download: 100},   // negative: skipped
		{UID: 2, Upload: 0, Download: 0},      // zero: skipped
	})
	if c.traffic["u1"] != 300 || c.traffic["u2"] != 50 || len(c.traffic) != 2 {
		t.Fatalf("traffic=%v", c.traffic)
	}
	// Second fresh drain adds on top.
	c.accumulateDynamicTraffic([]panel.UserTraffic{{UID: 1, Upload: 700, Download: 0}})
	if c.traffic["u1"] != 1000 {
		t.Fatalf("traffic u1=%d, want 1000", c.traffic["u1"])
	}

	// Disabled / invalid config: accumulator stays empty.
	off := dynamicController(cfg)
	off.LimitConfig.EnableDynamicSpeedLimit = false
	off.accumulateDynamicTraffic([]panel.UserTraffic{{UID: 1, Upload: 1000}})
	if len(off.traffic) != 0 {
		t.Fatalf("disabled but accumulated: %v", off.traffic)
	}
	bad := dynamicController(&conf.DynamicSpeedLimitConfig{Traffic: 0, SpeedLimit: 1, ExpireTime: 1})
	bad.accumulateDynamicTraffic([]panel.UserTraffic{{UID: 1, Upload: 1000}})
	if len(bad.traffic) != 0 {
		t.Fatalf("invalid config but accumulated: %v", bad.traffic)
	}
}

// Full path: accumulate past the threshold, SpeedChecker applies the
// dynamic limit to the limiter, resets the accumulator, prunes users
// who left, and CheckLimit then enforces the dynamic rate.
func TestSpeedCheckerAppliesDynamicLimit(t *testing.T) {
	limiter.Init()
	cfg := &conf.DynamicSpeedLimitConfig{Periodic: 60, Traffic: 1000, SpeedLimit: 1, ExpireTime: 10}
	c := dynamicController(cfg)
	c.limiter = limiter.AddLimiter("tag", &conf.LimitConfig{}, c.userList, map[int]int{})
	defer limiter.DeleteLimiter("tag")

	c.traffic = map[string]int64{"u1": 999, "u2": 1500, "gone": 5000}
	if err := c.SpeedChecker(); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.traffic["gone"]; ok {
		t.Fatal("stale user entry not pruned")
	}
	if c.traffic["u1"] != 999 {
		t.Fatalf("below-threshold entry touched: %v", c.traffic)
	}
	if _, ok := c.traffic["u2"]; ok {
		t.Fatal("triggered entry not reset")
	}
	// u2 now limited to 1 Mbps; u1 unlimited.
	b, reject := c.limiter.CheckLimit(format.UserTag("tag", "u2"), "1.2.3.4", true, false)
	if reject || b == nil || int64(b.Rate()) != 1000000/8 {
		t.Fatalf("u2 bucket=%v reject=%v", b, reject)
	}
	b, reject = c.limiter.CheckLimit(format.UserTag("tag", "u1"), "1.2.3.4", true, false)
	if reject || b != nil {
		t.Fatalf("u1 bucket=%v reject=%v, want unlimited", b, reject)
	}

	// Invalid config: checker is a no-op, nobody gets limited.
	c2 := dynamicController(&conf.DynamicSpeedLimitConfig{Traffic: 0, SpeedLimit: 1, ExpireTime: 10})
	c2.limiter = c.limiter
	c2.traffic = map[string]int64{"u1": 1 << 40}
	if err := c2.SpeedChecker(); err != nil {
		t.Fatal(err)
	}
	if b, _ := c.limiter.CheckLimit(format.UserTag("tag", "u1"), "1.2.3.4", true, false); b != nil {
		t.Fatal("invalid config limited a user")
	}
}

// startTasks must actually create (and start) the checker task for a
// valid config, refuse an invalid one, and floor pull/push intervals.
func TestStartTasksDynamicAndIntervalFloor(t *testing.T) {
	newCtl := func(cfg *conf.DynamicSpeedLimitConfig) *Controller {
		c := dynamicController(cfg)
		c.apiClient = &panel.Client{NodeType: "vless", NodeId: 1}
		return c
	}
	stop := func(c *Controller) {
		c.nodeInfoMonitorPeriodic.Close()
		c.userReportPeriodic.Close()
		if c.dynamicSpeedLimitPeriodic != nil {
			c.dynamicSpeedLimitPeriodic.Close()
		}
	}

	c := newCtl(&conf.DynamicSpeedLimitConfig{Periodic: 60, Traffic: 1000, SpeedLimit: 1, ExpireTime: 10})
	c.startTasks(&panel.NodeInfo{PullInterval: time.Second, PushInterval: 0})
	// Stop before the floored 5s pull interval fires: apiClient has
	// no HTTP client in this unit test.
	defer stop(c)
	if c.dynamicSpeedLimitPeriodic == nil {
		t.Fatal("dynamic task not created for valid config")
	}
	if c.traffic == nil {
		t.Fatal("traffic accumulator not initialized")
	}
	if got := c.nodeInfoMonitorPeriodic.GetInterval(); got != panel.MinPanelInterval {
		t.Fatalf("pull interval=%v, want floor %v", got, panel.MinPanelInterval)
	}
	if got := c.userReportPeriodic.GetInterval(); got != panel.DefaultPanelInterval {
		t.Fatalf("push interval=%v, want default %v", got, panel.DefaultPanelInterval)
	}

	bad := newCtl(&conf.DynamicSpeedLimitConfig{Periodic: 60, Traffic: 0, SpeedLimit: 1, ExpireTime: 10})
	bad.startTasks(&panel.NodeInfo{PullInterval: time.Hour, PushInterval: time.Hour})
	defer stop(bad)
	if bad.dynamicSpeedLimitPeriodic != nil {
		t.Fatal("dynamic task created for invalid config")
	}

	off := newCtl(nil)
	off.LimitConfig.EnableDynamicSpeedLimit = false
	off.startTasks(&panel.NodeInfo{PullInterval: time.Hour, PushInterval: time.Hour})
	defer stop(off)
	if off.dynamicSpeedLimitPeriodic != nil {
		t.Fatal("dynamic task created while disabled")
	}
}
