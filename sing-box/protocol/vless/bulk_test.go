package vless

import (
	"fmt"
	"testing"

	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-vmess/vless"
)

func BenchmarkBulkUsers(b *testing.B) {
	for _, n := range []int{2750, 10000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			users := make([]option.VLESSUser, n)
			for i := range users {
				id := fmt.Sprintf("00000000-0000-4000-8000-%012x", i+1)
				users[i] = option.VLESSUser{Name: id, UUID: id}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				h := &Inbound{service: vless.NewService[string](nil, nil)}
				if err := h.AddUsers(users); err != nil || len(h.users) != n {
					b.Fatalf("users=%d err=%v", len(h.users), err)
				}

			}
		})
	}
}
