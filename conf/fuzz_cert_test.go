package conf

import (
	"strings"
	"testing"
)

// FuzzCertPathExpand: {domain}/{email} substitution in cert paths.
// The substituted values come from local config, but a stray slash
// or ".." in CertDomain/Email must not silently relocate the cert
// or key file outside the directory the operator wrote in
// CertFile/KeyFile, and placeholders must not survive expansion.
func FuzzCertPathExpand(f *testing.F) {
	seeds := [][3]string{
		{"/etc/certs/{domain}/cert.pem", "a.example.com", "x@y.z"},
		{"/etc/certs/{email}.key", "a.example.com", "x@y.z"},
		{"{domain}/{email}/cert.pem", "../evil", "../../etc/passwd"},
		{"/etc/{domain}.pem", "a/b/c", "a/b"},
		{"/etc/{domain}.pem", "{email}", "{domain}"},
		{"/etc/{domain}{domain}.pem", "", ""},
		{"relative/{domain}.pem", "..", ".."},
		{"/etc/cert.pem", "a.example.com", "x@y.z"},
		{"{domain}", "a\\b", "c\\d"},
		{"/etc/{unknown}.pem", "a.example.com", "x@y.z"},
	}
	for _, s := range seeds {
		f.Add(s[0], s[1], s[2])
	}
	f.Fuzz(func(t *testing.T, p, domain, email string) {
		if len(p) > 4096 || len(domain) > 4096 || len(email) > 4096 {
			t.Skip()
		}
		c := &CertConfig{CertDomain: domain, Email: email, CertFile: p, KeyFile: p}
		out := c.ExpandedCertFile()
		if strings.Contains(out, "{domain}") || strings.Contains(out, "{email}") {
			// Only acceptable if the template itself had no
			// placeholder and the value reintroduced one is
			// exactly what we forbid; either way flag it when
			// the template asked for expansion.
			if strings.Contains(p, "{domain}") || strings.Contains(p, "{email}") {
				t.Fatalf("placeholder survived expansion: %q -> %q (domain=%q email=%q)", p, out, domain, email)
			}
		}
		// Substitution must not add path separators: the number
		// of '/' in the output equals the template's.
		if got, want := strings.Count(out, "/"), strings.Count(p, "/"); got != want {
			t.Fatalf("expansion changed path depth: %q -> %q (%d -> %d slashes)", p, out, want, got)
		}
		if strings.ContainsRune(out, '\x00') && !strings.ContainsRune(p, '\x00') {
			t.Fatalf("NUL introduced by expansion: %q", out)
		}
		var nilCfg *CertConfig
		if nilCfg.ExpandedCertFile() != "" || nilCfg.ExpandPath(p) != p {
			t.Fatal("nil CertConfig must be a no-op")
		}
	})
}
