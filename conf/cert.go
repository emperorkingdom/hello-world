package conf

import "strings"

type CertConfig struct {
	CertMode         string            `json:"CertMode"` // none, file, http, dns
	RejectUnknownSni bool              `json:"RejectUnknownSni"`
	CertDomain       string            `json:"CertDomain"`
	CertFile         string            `json:"CertFile"`
	KeyFile          string            `json:"KeyFile"`
	Provider         string            `json:"Provider"` // alidns, cloudflare, gandi, godaddy....
	Email            string            `json:"Email"`
	DNSEnv           map[string]string `json:"DNSEnv"`
	// AllowPlaintext silences the CertMode none warning for nodes
	// intentionally behind a CDN/reverse proxy doing TLS termination.
	AllowPlaintext bool `json:"AllowPlaintext"`
}

func NewCertConfig() *CertConfig {
	// Default is "" (unconfigured), distinct from explicit "none"
	// (intentional plaintext), so a forgotten CertConfig on a TLS
	// node can be warned about loudly instead of silently serving
	// plaintext. All consumers treat "" and "none" alike.
	return &CertConfig{}
}

// ExpandPath expands the {domain} / {email} placeholders allowed in
// CertFile/KeyFile. Every consumer (lego, self-signed generation and
// the three cores' TLS config) must use the expanded path; previously
// only lego's read/write expanded them, so a placeholder path made
// the core look for a literal "{domain}" file and fail to start.
func (c *CertConfig) ExpandPath(p string) string {
	if c == nil {
		return p
	}
	r := strings.NewReplacer(
		"{domain}", sanitizePlaceholderValue(c.CertDomain),
		"{email}", sanitizePlaceholderValue(c.Email))
	return r.Replace(p)
}

// sanitizePlaceholderValue keeps a substituted domain/email from
// changing the shape of the path the operator wrote: separators,
// NUL and leftover placeholders in the value itself (CertDomain
// "{email}", Email "../../x") must not relocate the cert/key file
// or survive expansion. Legitimate domains/emails contain none of
// these, so normal configs are unchanged.
func sanitizePlaceholderValue(v string) string {
	for strings.Contains(v, "{domain}") || strings.Contains(v, "{email}") {
		v = strings.ReplaceAll(v, "{domain}", "")
		v = strings.ReplaceAll(v, "{email}", "")
	}
	return strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == '\x00' {
			return '_'
		}
		return r
	}, v)
}

func (c *CertConfig) ExpandedCertFile() string {
	if c == nil {
		return ""
	}
	return c.ExpandPath(c.CertFile)
}

func (c *CertConfig) ExpandedKeyFile() string {
	if c == nil {
		return ""
	}
	return c.ExpandPath(c.KeyFile)
}
