package node

import (
	"path/filepath"
	"testing"
)

func Test_generateSelfSslCertificate(t *testing.T) {
	d := t.TempDir()
	if err := generateSelfSslCertificate("domain.com", filepath.Join(d, "1.pem"), filepath.Join(d, "1.key")); err != nil {
		t.Fatal(err)
	}
}
