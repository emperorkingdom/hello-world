package hy2

import (
	"crypto/tls"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/apernet/hysteria/core/v2/server"
)

// The cert reloader caches by file stamp: unchanged files return
// the same certificate object without re-parsing (handshake flood
// protection), a swapped pair is picked up, and a corrupt pair
// falls back to the last good certificate.
func TestCertReloaderStampCache(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "cert.pem")
	keyPath := filepath.Join(dir, "key.pem")
	certPEM, keyPEM := hy2SimPair(t, 1)
	if err := os.WriteFile(certPath, certPEM, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0600); err != nil {
		t.Fatal(err)
	}
	initial, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	r := &certReloader{certFile: certPath, keyFile: keyPath, lastGood: &initial}

	first := r.load()
	second := r.load()
	if first != second {
		t.Fatal("unchanged files re-parsed: stamp cache not working")
	}

	// Swap in a new pair (different serial, ensure mtime differs).
	time.Sleep(10 * time.Millisecond)
	certPEM2, keyPEM2 := hy2SimPair(t, 2)
	if err := os.WriteFile(certPath, certPEM2, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, keyPEM2, 0600); err != nil {
		t.Fatal(err)
	}
	third := r.load()
	if third == first {
		t.Fatal("swapped cert pair not picked up")
	}

	// Corrupt the key: fall back to last good, repeatedly.
	time.Sleep(10 * time.Millisecond)
	if err := os.WriteFile(keyPath, []byte("not a key"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := r.load(); got != third {
		t.Fatal("corrupt pair did not fall back to last good cert")
	}
	if got := r.load(); got != third {
		t.Fatal("corrupt pair fallback not stable")
	}
}

// Concurrent stream trace/untrace/close must not race or leak
// entries. Run with -race.
func TestHookStreamChurnRace(t *testing.T) {
	h := &HookServer{Tag: "tag"}
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				s := &fakeStream{}
				h.TraceStream(s, &server.StreamStats{AuthID: "u1"})
				h.UntraceStream(s)
			}
		}(w)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			h.closeUserStreams([]string{"u1"})
		}
	}()
	wg.Wait()
	h.closeUserStreams([]string{"u1"})
	h.streamsMu.Lock()
	defer h.streamsMu.Unlock()
	if len(h.streams) != 0 || len(h.streamOwner) != 0 {
		t.Fatalf("stream tracking leaked: streams=%d owner=%d",
			len(h.streams), len(h.streamOwner))
	}
}
