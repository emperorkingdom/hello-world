package hy2

import (
	"crypto/rand"
	"net"
	"net/netip"
	"sync"

	"github.com/apernet/quic-go"
)

// Hysteria otherwise generates a new stateless reset key on every
// NewServer. After an in-process reload, clients reusing the old QUIC
// session then ignore the new listener's reset and wait for idle timeout.
// Retain only per-endpoint reset keys, never authentication/session data.
var reloadKeys = resetKeys{keys: make(map[netip.AddrPort]*quic.StatelessResetKey)}

type resetKeys struct {
	mu   sync.Mutex
	keys map[netip.AddrPort]*quic.StatelessResetKey
}

func (r *resetKeys) forListener(addr net.Addr) *quic.StatelessResetKey {
	udp, ok := addr.(*net.UDPAddr)
	if !ok {
		return nil
	}
	endpoint := udp.AddrPort()
	if !endpoint.IsValid() || endpoint.Port() == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if key := r.keys[endpoint]; key != nil {
		return key
	}
	// Bound retained state even if the panel continuously changes ports.
	// Beyond this bound use Hysteria's normal per-listener random key.
	if len(r.keys) >= 256 {
		return nil
	}
	key := new(quic.StatelessResetKey)
	rand.Read(key[:])
	r.keys[endpoint] = key
	return key
}
