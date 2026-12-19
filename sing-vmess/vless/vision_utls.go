//go:build with_utls

package vless

import (
	"net"
	"reflect"
	"unsafe"

	N "github.com/sagernet/sing/common/network"

	utls "github.com/metacubex/utls"
	"github.com/xtls/reality"
)

func init() {
	tlsRegistry = append(tlsRegistry, func(conn net.Conn) (loaded bool, netConn net.Conn, reflectType reflect.Type, reflectPointer uintptr) {
		uConn, loaded := N.CastReader[*utls.UConn](conn)
		if loaded {
			return true, uConn.NetConn(), reflect.TypeOf(uConn.Conn).Elem(), uintptr(unsafe.Pointer(uConn.Conn))
		}
		tlsConn, loaded := N.CastReader[*utls.Conn](conn)
		if loaded {
			return true, tlsConn.NetConn(), reflect.TypeOf(tlsConn).Elem(), uintptr(unsafe.Pointer(tlsConn))
		}
		// V2bX: sing-box reality server uses xtls/reality (see sing-box/common/tls/reality_server.go)
		realityConn, loaded := N.CastReader[*reality.Conn](conn)
		if loaded {
			return true, realityConn.NetConn(), reflect.TypeOf(realityConn).Elem(), uintptr(unsafe.Pointer(realityConn))
		}
		return
	})
}
