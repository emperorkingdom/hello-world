package vmess_test

import (
	"bytes"
	"context"
	"net"
	"testing"

	"github.com/sagernet/sing-vmess"
	"github.com/sagernet/sing-vmess/vless"
	M "github.com/sagernet/sing/common/metadata"
)

type inputConn struct {
	net.Conn
	data *bytes.Reader
}

func (c *inputConn) Read(p []byte) (int, error) { return c.data.Read(p) }

// Exercise real handshake readers and snapshot updates concurrently. No sockets.
func TestSyncDuringHandshake(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000001"
	for _, proto := range []string{"vmess", "vless"} {
		t.Run(proto, func(t *testing.T) {
			m := vmess.NewService[string](nil)
			v := vless.NewService[string](nil, nil)
			ids := []string{id}
			update := func() {
				if proto == "vmess" {
					if err := m.UpdateUsers(ids, ids, []int{0}); err != nil {
						t.Error(err)
					}
				} else {
					v.UpdateUsers(ids, ids, []string{vless.FlowVision})
				}
			}
			update()
			done := make(chan struct{})
			go func() {
				defer close(done)
				for i := 0; i < 200; i++ {
					update()
				}
			}()
			for i := 0; i < 200; i++ {
				data := make([]byte, 100)
				var err error
				if proto == "vmess" {
					err = m.NewConnection(context.Background(), &inputConn{data: bytes.NewReader(data)}, M.Socksaddr{}, nil)
				} else {
					data[7] = 64
					data[9] = 128
					data[16] = 1
					data[18] = vmess.CommandMux
					err = v.NewConnection(context.Background(), &inputConn{data: bytes.NewReader(data)}, M.Socksaddr{}, nil)
				}
				if err == nil {
					t.Error("invalid handshake accepted")
				}
			}
			<-done
		})
	}
}
