package hy2

import (
	"net"
	"net/netip"
	"testing"

	"github.com/apernet/quic-go"
)

func TestReloadKeyScope(t *testing.T) {
	store := resetKeys{keys: make(map[netip.AddrPort]*quic.StatelessResetKey)}
	a := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 5000}
	key := store.forListener(a)
	if key == nil || store.forListener(a) != key {
		t.Fatal("key changed during reload")
	}
	a.Port++
	if next := store.forListener(a); next == nil || next == key {
		t.Fatal("listener isolation")
	}
	for i := 0; i < 1000; i++ {
		a.Port++
		store.forListener(a)
	}
	if len(store.keys) != 256 || store.forListener(a) != nil {
		t.Fatal("unbounded reset keys")
	}
}
