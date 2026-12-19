package hy2

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/emperorkingdom/hello-world/conf"
)

func hy2SimPair(t *testing.T, serial int64) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: "node.example.com"},
		DNSNames:     []string{"node.example.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(90 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

// During an ACME renewal swap (new key in place, cert not yet, or a
// corrupt pair on disk) handshakes must keep serving the last good
// certificate instead of failing; once the new pair is complete it
// is picked up without a node reload.
func TestHy2GetCertificateFallsBackToLastGood(t *testing.T) {
	dir := t.TempDir()
	certFile := filepath.Join(dir, "cert.pem")
	keyFile := filepath.Join(dir, "key.pem")
	oldCert, oldKey := hy2SimPair(t, 1)
	newCert, newKey := hy2SimPair(t, 2)
	if err := os.WriteFile(certFile, oldCert, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, oldKey, 0600); err != nil {
		t.Fatal(err)
	}
	n := &Hysteria2node{}
	tlsCfg, err := n.getTLSConfig(&conf.Options{CertConfig: &conf.CertConfig{
		CertMode: "dns", CertFile: certFile, KeyFile: keyFile,
	}})
	if err != nil {
		t.Fatal(err)
	}
	oldLeaf := tlsCfg.Certificates[0].Certificate[0]

	// Mid-swap: new key, old cert -> mismatched pair on disk.
	if err := os.WriteFile(keyFile, newKey, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := tlsCfg.GetCertificate(nil)
	if err != nil {
		t.Fatalf("mid-swap handshake failed: %v", err)
	}
	if !bytes.Equal(got.Certificate[0], oldLeaf) {
		t.Fatal("mid-swap handshake did not serve the last good cert")
	}

	// Corrupt cert file: still last good.
	if err := os.WriteFile(certFile, []byte("garbage"), 0644); err != nil {
		t.Fatal(err)
	}
	got, err = tlsCfg.GetCertificate(nil)
	if err != nil || !bytes.Equal(got.Certificate[0], oldLeaf) {
		t.Fatalf("corrupt pair: got=%v err=%v, want last good", got, err)
	}

	// Completed renewal: new pair is served.
	if err := os.WriteFile(certFile, newCert, 0644); err != nil {
		t.Fatal(err)
	}
	got, err = tlsCfg.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(got.Certificate[0], oldLeaf) {
		t.Fatal("completed renewal was not picked up")
	}
}
