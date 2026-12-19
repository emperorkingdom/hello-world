package rate

import (
	"net"
	"testing"
	"time"

	"github.com/juju/ratelimit"
	"github.com/sagernet/sing/common/buf"
	M "github.com/sagernet/sing/common/metadata"
)

type fakePacketConn struct {
	payload int
}

func (f *fakePacketConn) ReadPacket(buff *buf.Buffer) (M.Socksaddr, error) {
	buff.Write(make([]byte, f.payload))
	return M.Socksaddr{}, nil
}

func (f *fakePacketConn) WritePacket(buff *buf.Buffer, destination M.Socksaddr) error {
	buff.Reset()
	return nil
}

func (f *fakePacketConn) FrontHeadroom() int                 { return 23 }
func (f *fakePacketConn) RearHeadroom() int                  { return 16 }
func (f *fakePacketConn) Close() error                       { return nil }
func (f *fakePacketConn) LocalAddr() net.Addr                { return nil }
func (f *fakePacketConn) SetDeadline(t time.Time) error      { return nil }
func (f *fakePacketConn) SetReadDeadline(t time.Time) error  { return nil }
func (f *fakePacketConn) SetWriteDeadline(t time.Time) error { return nil }

func TestPacketConnRateLimiterThrottles(t *testing.T) {
	// 1000 bytes/sec, capacity 1000: first 1000 bytes free, next 1000
	// must wait roughly one second.
	bucket := ratelimit.NewBucketWithRate(1000, 1000)
	conn := NewPacketConnRateLimiter(&fakePacketConn{payload: 1000}, bucket)

	start := time.Now()
	buffer := buf.NewSize(2048)
	if _, err := conn.ReadPacket(buffer); err != nil {
		t.Fatal(err)
	}
	buffer.Reset()
	if _, err := conn.ReadPacket(buffer); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	if elapsed < 800*time.Millisecond {
		t.Fatalf("second packet not throttled: elapsed %v", elapsed)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("throttling too aggressive: elapsed %v", elapsed)
	}
}

func TestPacketConnHeadroomDelegates(t *testing.T) {
	// Regression: without headroom delegation, sing's packet copy
	// allocates buffers with no front headroom and shadowsocks AEAD
	// WritePacket panics in ExtendHeader (buffer overflow).
	conn := NewPacketConnRateLimiter(&fakePacketConn{}, ratelimit.NewBucketWithRate(1000, 1000))
	if got := conn.FrontHeadroom(); got != 23 {
		t.Fatalf("FrontHeadroom = %d, want 23", got)
	}
	if got := conn.RearHeadroom(); got != 16 {
		t.Fatalf("RearHeadroom = %d, want 16", got)
	}
}
