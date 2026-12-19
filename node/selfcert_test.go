package node

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Self-signed certs for IP-literal domains (incl. IPv6) need an IP
// SAN, and NotBefore is backdated for client clock skew.
func TestGenerateSelfSignedIPAndDomain(t *testing.T) {
	for _, domain := range []string{"example.com", "1.2.3.4", "::1", "[2001:db8::1]"} {
		dir := t.TempDir()
		certPath := filepath.Join(dir, "cert.pem")
		keyPath := filepath.Join(dir, "key.pem")
		if err := generateSelfSslCertificate(domain, certPath, keyPath); err != nil {
			t.Fatalf("%s: %v", domain, err)
		}
		if _, err := tls.LoadX509KeyPair(certPath, keyPath); err != nil {
			t.Fatalf("%s: pair does not load: %v", domain, err)
		}
		raw, _ := os.ReadFile(certPath)
		block, _ := pem.Decode(raw)
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		if domain == "example.com" {
			if len(cert.DNSNames) != 1 || cert.DNSNames[0] != domain {
				t.Fatalf("DNS SAN=%v", cert.DNSNames)
			}
		} else if len(cert.IPAddresses) != 1 {
			t.Fatalf("%s: IP SAN=%v, DNS SAN=%v", domain, cert.IPAddresses, cert.DNSNames)
		}
		if !cert.NotBefore.Before(time.Now().Add(-30 * time.Minute)) {
			t.Fatalf("NotBefore %v not backdated", cert.NotBefore)
		}
		st, err := os.Stat(keyPath)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0600 {
			t.Fatalf("key perm=%o, want 600", st.Mode().Perm())
		}
	}
	if err := generateSelfSslCertificate("", filepath.Join(t.TempDir(), "c"), filepath.Join(t.TempDir(), "k")); err == nil {
		t.Fatal("empty domain accepted")
	}
}
