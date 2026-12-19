package node

import (
	"encoding/json"
	"path"
	"strings"
	"testing"

	"github.com/emperorkingdom/hello-world/conf"
)

// FuzzCertAndLegoUserParse: certificate PEM parsing, lego account
// JSON/key decoding and the lego user-file path derivation must
// never panic, and a hostile Email value must not relocate the
// account file (which holds a private key) outside <certdir>/user/.
func FuzzCertAndLegoUserParse(f *testing.F) {
	seeds := []string{
		"-----BEGIN CERTIFICATE-----\nMA==\n-----END CERTIFICATE-----\n",
		"-----BEGIN EC PRIVATE KEY-----\nMA==\n-----END EC PRIVATE KEY-----\n",
		`{"Email":"x@y.z","Registration":null,"Key":"-----BEGIN EC PRIVATE KEY-----\nMA==\n-----END EC PRIVATE KEY-----\n"}`,
		`{"Email":"../../evil","Key":""}`,
		"",
		"\x00\xff\xfe",
		strings.Repeat("A", 100000),
		"-----BEGIN CERTIFICATE-----" + strings.Repeat("A", 10000),
	}
	for _, s := range seeds {
		f.Add([]byte(s), "x@y.z", "/etc/certs/{domain}/cert.pem")
		f.Add([]byte(s), "../../evil", "/etc/certs/cert.pem")
		f.Add([]byte(s), "a/b@c", "cert.pem")
	}
	f.Fuzz(func(t *testing.T, data []byte, email, certFile string) {
		if len(data) > 256<<10 || len(email) > 4096 || len(certFile) > 4096 {
			t.Skip()
		}
		l := &Lego{}
		_, _ = l.CheckCert(data)
		u := &User{}
		_, _ = u.DecodePrivate(string(data))
		var u2 User
		if json.Unmarshal(data, &u2) == nil {
			_, _ = u2.DecodePrivate(u2.KeyEncoded)
		}
		cfg := &conf.CertConfig{CertDomain: "a.example.com", Email: email, CertFile: certFile}
		p := legoUserPath(cfg)
		wantDir := path.Join(path.Dir(cfg.ExpandedCertFile()), "user")
		if path.Dir(p) != wantDir {
			t.Fatalf("lego user path escaped: email=%q certFile=%q -> %q, want dir %q", email, certFile, p, wantDir)
		}
		if strings.ContainsRune(path.Base(p), '\x00') {
			t.Fatalf("NUL in lego user path %q", p)
		}
		// pathDir must always return a usable directory.
		if pathDir(string(data)) == "" {
			t.Fatal("pathDir returned empty")
		}
	})
}
