package rate

import (
	"github.com/juju/ratelimit"
	"github.com/sagernet/sing/common/buf"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/common/network"
)

// PacketConn wraps a packet connection with a shared rate-limit bucket.
// It deliberately does not implement Upstream/UnwrapPacketReader/
// UnwrapPacketWriter: sing's packet copy unwraps counter wrappers to the
// upstream reader/writer, and this wrapper must stay in that path so
// ReadPacket/WritePacket actually throttle.
type PacketConn struct {
	network.PacketConn
	limiter *ratelimit.Bucket
}

func NewPacketConnRateLimiter(c network.PacketConn, l *ratelimit.Bucket) *PacketConn {
	return &PacketConn{
		PacketConn: c,
		limiter:    l,
	}
}

// FrontHeadroom/RearHeadroom must delegate to the wrapped conn:
// sing's packet copy sizes buffers from CalculateFrontHeadroom(writer),
// which stops at this wrapper (no Upstream), so without these the
// buffer gets no headroom and protocol writers that ExtendHeader
// (e.g. shadowsocks AEAD) panic with buffer overflow.
func (c *PacketConn) FrontHeadroom() int {
	return network.CalculateFrontHeadroom(c.PacketConn)
}

func (c *PacketConn) RearHeadroom() int {
	return network.CalculateRearHeadroom(c.PacketConn)
}

func (c *PacketConn) ReadPacket(buff *buf.Buffer) (destination M.Socksaddr, err error) {
	destination, err = c.PacketConn.ReadPacket(buff)
	if err == nil && buff.Len() > 0 {
		c.limiter.Wait(int64(buff.Len()))
	}
	return destination, err
}

func (c *PacketConn) WritePacket(buff *buf.Buffer, destination M.Socksaddr) error {
	n := buff.Len()
	err := c.PacketConn.WritePacket(buff, destination)
	if err == nil && n > 0 {
		c.limiter.Wait(int64(n))
	}
	return err
}
