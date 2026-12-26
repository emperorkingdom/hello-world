package vless

import (
	"crypto/tls"
	"net"
	"runtime"
	"testing"
)

func TestVisionTLSLayout(t *testing.T) {
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	conn := tls.Server(left, &tls.Config{})
	vision, err := NewVisionConn(conn, conn, [16]byte{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	if vision.input.Len() != 0 || vision.rawInputBuffer() == nil || vision.rawInputBuffer().Len() != 0 {
		t.Fatal("unexpected TLS input layout")
	}
}
