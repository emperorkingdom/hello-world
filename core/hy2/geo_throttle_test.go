package hy2

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

func TestLogThrottleWindow(t *testing.T) {
	now := time.Now()
	th := &logThrottle{now: func() time.Time { return now }}
	if !th.allow() {
		t.Fatal("first log suppressed")
	}
	now = now.Add(30 * time.Second)
	if th.allow() {
		t.Fatal("second log within window allowed")
	}
	now = now.Add(31 * time.Second)
	if !th.allow() {
		t.Fatal("log after window suppressed")
	}
}

// A negative GeoUpdateInterval must not re-download on every reload.
func TestGeoShouldDownloadNegativeInterval(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "geoip.dat")
	if err := os.WriteFile(path, []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}
	l := &GeoLoader{UpdateInterval: -time.Hour, Logger: zap.NewNop()}
	if l.shouldDownload(path) {
		t.Fatal("fresh file with negative interval marked for download")
	}
	l.UpdateInterval = time.Nanosecond
	// Backdate the file so any positive interval is exceeded.
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if !l.shouldDownload(path) {
		t.Fatal("stale file not marked for download")
	}
}

// An oversized geo download is an explicit error and leaves no
// temp file (and does not replace the target).
func TestGeoDownloadOverflow(t *testing.T) {
	oldMax := geoMaxDownloadBytes
	geoMaxDownloadBytes = 16
	defer func() { geoMaxDownloadBytes = oldMax }()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 1024)))
	}))
	defer srv.Close()

	dir := t.TempDir()
	t.Chdir(dir)
	l := &GeoLoader{Logger: zap.NewNop()}
	target := filepath.Join(dir, "geoip.dat")
	err := l.downloadAndCheck(target, srv.URL, func(string) error { return nil })
	if err == nil {
		t.Fatal("oversized download accepted")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("target created from oversized download: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".hysteria-geoloader") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

func TestFormatAddressIPv6(t *testing.T) {
	for ip, want := range map[string]string{
		"0.0.0.0":   "0.0.0.0:443",
		"::":        "[::]:443",
		"[::1]":     "[::1]:443",
		"127.0.0.1": "127.0.0.1:443",
		"":          ":443",
	} {
		if got := formatAddress(ip, 443); got != want {
			t.Fatalf("formatAddress(%q)=%q, want %q", ip, got, want)
		}
	}
}
