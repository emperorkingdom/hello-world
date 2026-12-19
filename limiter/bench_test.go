package limiter

import (
	"fmt"
	"testing"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/common/format"
	"github.com/emperorkingdom/hello-world/conf"
)

func benchLimiter(users int) *Limiter {
	Init()
	list := make([]panel.UserInfo, users)
	for i := range list {
		list[i] = panel.UserInfo{
			Id:          i + 1,
			Uuid:        fmt.Sprintf("uuid-%d", i),
			DeviceLimit: 3,
		}
	}
	return AddLimiter("bench", &conf.LimitConfig{}, list, map[int]int{})
}

func BenchmarkCheckLimitExistingIP(b *testing.B) {
	l := benchLimiter(2750)
	taguuid := format.UserTag("bench", "uuid-100")
	if _, reject := l.CheckLimit(taguuid, "1.2.3.4", true, true); reject {
		b.Fatal("rejected")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, reject := l.CheckLimit(taguuid, "1.2.3.4", true, true)
		if reject {
			b.Fatal("rejected")
		}
	}
}

func BenchmarkCheckLimitNewIP(b *testing.B) {
	l := benchLimiter(2750)
	taguuid := format.UserTag("bench", "uuid-100")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ip := fmt.Sprintf("10.%d.%d.%d", i>>16&0xff, i>>8&0xff, i&0xff)
		l.CheckLimit(taguuid, ip, true, true)
		// keep the online set small like the periodic reset does
		if i%1000 == 999 {
			l.UserOnlineIP.Delete(taguuid)
			l.OldUserOnline.Range(func(k, _ interface{}) bool {
				l.OldUserOnline.Delete(k)
				return true
			})
		}
	}
}

func BenchmarkCheckDomainRule(b *testing.B) {
	for _, n := range []int{1, 20, 100} {
		b.Run(fmt.Sprintf("rules=%d", n), func(b *testing.B) {
			l := benchLimiter(1)
			rules := &panel.Rules{}
			for i := 0; i < n; i++ {
				rules.Regexp = append(rules.Regexp, fmt.Sprintf(`blocked%d\.example\.com$`, i))
			}
			if err := l.UpdateRule(rules); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if l.CheckDomainRule("www.normal-site.com") {
					b.Fatal("false positive")
				}
			}
		})
	}
}

func BenchmarkGetOnlineDevice2750(b *testing.B) {
	l := benchLimiter(2750)
	for i := 0; i < 2750; i++ {
		l.CheckLimit(format.UserTag("bench", fmt.Sprintf("uuid-%d", i)),
			fmt.Sprintf("10.0.%d.%d", i>>8, i&0xff), true, true)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// re-populate after each drain
		b.StopTimer()
		for j := 0; j < 2750; j++ {
			l.CheckLimit(format.UserTag("bench", fmt.Sprintf("uuid-%d", j)),
				fmt.Sprintf("10.0.%d.%d", j>>8, j&0xff), true, true)
		}
		b.StartTimer()
		if _, err := l.GetOnlineDevice(); err != nil {
			b.Fatal(err)
		}
	}
}
