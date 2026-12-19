package node

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"encoding/json"

	"github.com/go-acme/lego/v4/certificate"
	"github.com/go-acme/lego/v4/challenge/http01"
	"github.com/go-acme/lego/v4/providers/dns"
	"github.com/go-acme/lego/v4/registration"

	"github.com/emperorkingdom/hello-world/common/file"
	"github.com/emperorkingdom/hello-world/conf"
	"github.com/go-acme/lego/v4/certcrypto"
	"github.com/go-acme/lego/v4/lego"
)

type Lego struct {
	client *lego.Client
	config *conf.CertConfig
	// now is the clock for expiry decisions; nil means time.Now.
	// Tests inject a fixed clock so the 30-day boundary can be
	// simulated without waiting or backdating real certificates.
	now func() time.Time
	// obtain/renew are the ACME calls; nil means the real lego
	// client. Tests inject fakes to simulate the full renewal
	// path (success, failure, corrupt on-disk state) offline.
	obtain func(certificate.ObtainRequest) (*certificate.Resource, error)
	renew  func(certificate.Resource) (*certificate.Resource, error)
}

func (l *Lego) clock() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}

func (l *Lego) obtainCert(req certificate.ObtainRequest) (*certificate.Resource, error) {
	if l.obtain != nil {
		return l.obtain(req)
	}
	if l.client == nil {
		return nil, fmt.Errorf("lego client not initialized")
	}
	return l.client.Certificate.Obtain(req)
}

func (l *Lego) renewCert(res certificate.Resource) (*certificate.Resource, error) {
	if l.renew != nil {
		return l.renew(res)
	}
	if l.client == nil {
		return nil, fmt.Errorf("lego client not initialized")
	}
	return l.client.Certificate.Renew(res, true, false, "")
}

// legoUserPath derives the ACME account file (holds a private key)
// next to the certificate. Email is operator config, but a stray
// separator in it ("../../x") must not relocate that file; normal
// emails contain no separators and keep their historical name.
func legoUserPath(config *conf.CertConfig) string {
	email := strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == '\x00' {
			return '_'
		}
		return r
	}, config.Email)
	return path.Join(path.Dir(config.ExpandedCertFile()),
		"user",
		fmt.Sprintf("user-%s.json", email))
}

func NewLego(config *conf.CertConfig) (*Lego, error) {
	user, err := NewLegoUser(legoUserPath(config),
		config.Email)
	if err != nil {
		return nil, fmt.Errorf("create user error: %s", err)
	}
	c := lego.NewConfig(user)
	//c.CADirURL = "http://192.168.99.100:4000/directory"
	c.Certificate.KeyType = certcrypto.RSA2048
	client, err := lego.NewClient(c)
	if err != nil {
		return nil, err
	}
	l := Lego{
		client: client,
		config: config,
	}
	err = l.SetProvider()
	if err != nil {
		return nil, fmt.Errorf("set provider error: %s", err)
	}
	return &l, nil
}

func checkPath(p string) error {
	if !file.IsExist(path.Dir(p)) {
		err := os.MkdirAll(path.Dir(p), 0755)
		if err != nil {
			return fmt.Errorf("create dir error: %s", err)
		}
	}
	return nil
}

// dnsEnvMu serializes DNSEnv injection: lego's provider factory only
// reads process environment, so concurrent nodes (renewal goroutines)
// could overwrite each other's credentials, and injected values used
// to leak for the process lifetime (a node with empty DNSEnv silently
// reused the previous node's credentials). Most providers capture
// credentials at construction, but some read the environment lazily
// at Present time (exec scripts inherit it; SDK credential chains
// such as route53/gcloud resolve env on each request), so the
// injection is held for the whole Obtain/Renew operation, not just
// provider construction. That also means two nodes' ACME operations
// never overlap in dns mode: renewals are daily and rare, and
// credential isolation beats parallelism here.
var dnsEnvMu sync.Mutex

// injectDNSEnv sets env in the process environment and returns a
// restore function. The caller must hold dnsEnvMu.
func injectDNSEnv(env map[string]string) (func(), error) {
	type savedEnv struct {
		v  string
		ok bool
	}
	saved := make(map[string]savedEnv, len(env))
	restore := func() {
		for k, o := range saved {
			if o.ok {
				os.Setenv(k, o.v)
			} else {
				os.Unsetenv(k)
			}
		}
	}
	for k, v := range env {
		ov, ok := os.LookupEnv(k)
		saved[k] = savedEnv{ov, ok}
		if err := os.Setenv(k, v); err != nil {
			restore()
			return nil, fmt.Errorf("set DNSEnv %s error: %s", k, err)
		}
	}
	return restore, nil
}

func constructDNSProvider(name string, env map[string]string) (interface {
	Present(domain, token, keyAuth string) error
	CleanUp(domain, token, keyAuth string) error
}, error) {
	dnsEnvMu.Lock()
	defer dnsEnvMu.Unlock()
	restore, err := injectDNSEnv(env)
	if err != nil {
		return nil, err
	}
	defer restore()
	return dns.NewDNSChallengeProviderByName(name)
}

// acquireDNSEnv holds this node's DNSEnv in the process environment
// for a whole ACME operation (see dnsEnvMu). Non-dns modes are a
// no-op. The returned release must be called exactly once.
func (l *Lego) acquireDNSEnv() (func(), error) {
	if l.config == nil || l.config.CertMode != "dns" {
		return func() {}, nil
	}
	dnsEnvMu.Lock()
	restore, err := injectDNSEnv(l.config.DNSEnv)
	if err != nil {
		dnsEnvMu.Unlock()
		return nil, err
	}
	return func() {
		restore()
		dnsEnvMu.Unlock()
	}, nil
}

func (l *Lego) SetProvider() error {
	switch l.config.CertMode {
	case "http":
		err := l.client.Challenge.SetHTTP01Provider(http01.NewProviderServer("", "80"))
		if err != nil {
			return err
		}
	case "dns":
		p, err := constructDNSProvider(l.config.Provider, l.config.DNSEnv)
		if err != nil {
			return fmt.Errorf("create dns challenge provider error: %s", err)
		}
		err = l.client.Challenge.SetDNS01Provider(p)
		if err != nil {
			return fmt.Errorf("set dns provider error: %s", err)
		}
	}
	return nil
}

// validateCertPaths rejects configs that would burn an ACME order
// and then fail (or destroy the pair) at write time.
func (l *Lego) validateCertPaths() error {
	if l.config == nil {
		return fmt.Errorf("cert config is nil")
	}
	if l.config.CertDomain == "" {
		return fmt.Errorf("cert domain is empty")
	}
	certFile, keyFile := l.config.ExpandedCertFile(), l.config.ExpandedKeyFile()
	if certFile == "" || keyFile == "" {
		return fmt.Errorf("cert file path or key file path not exist")
	}
	if certFile == keyFile {
		return fmt.Errorf("cert file and key file are the same path: %s", certFile)
	}
	return nil
}

func (l *Lego) CreateCert() error {
	release, err := l.acquireDNSEnv()
	if err != nil {
		return err
	}
	defer release()
	return l.createCertLocked()
}

// createCertLocked is CreateCert with DNSEnv already held; internal
// fallbacks must use it or they would deadlock on dnsEnvMu.
func (l *Lego) createCertLocked() error {
	if err := l.validateCertPaths(); err != nil {
		return err
	}
	request := certificate.ObtainRequest{
		Domains: []string{l.config.CertDomain},
		Bundle:  true,
	}
	certificates, err := l.obtainCert(request)
	if err != nil {
		return fmt.Errorf("obtain certificate error: %s", err)
	}
	if err := l.writeCert(certificates); err != nil {
		return fmt.Errorf("write certificate error: %s", err)
	}
	return nil
}

// certAction is what the on-disk certificate needs.
type certAction int

const (
	certOK      certAction = iota // fresh and for the right domain
	certRenew                     // expiring / not yet valid: lego Renew
	certReplace                   // wrong domain: fresh Obtain (lego
	// Renew extracts domains from the OLD certificate and would
	// happily re-issue for the old domain forever)
)

// RenewCert renews the certificate if it expires within 30 days and
// reports whether the files on disk changed (the caller must reload
// the node then; sing/xray only read the cert at inbound creation).
// A missing, corrupt or mismatched cert/key, or a cert for a
// different domain than configured, falls back to a fresh Obtain
// instead of failing every daily retry forever. On any ACME or
// write failure the previous files are left untouched, so the
// running node keeps serving the old certificate.
func (l *Lego) RenewCert() (bool, error) {
	release, err := l.acquireDNSEnv()
	if err != nil {
		return false, err
	}
	defer release()
	return l.renewCertLocked()
}

func (l *Lego) renewCertLocked() (bool, error) {
	if err := l.validateCertPaths(); err != nil {
		return false, err
	}
	reobtain := func(why string) (bool, error) {
		if err := l.createCertLocked(); err != nil {
			return false, fmt.Errorf("%s, re-obtain failed: %s", why, err)
		}
		return true, nil
	}
	certPEM, err := os.ReadFile(l.config.ExpandedCertFile())
	if err != nil {
		return reobtain("read cert file error")
	}
	action, err := l.checkCertAt(certPEM, l.clock())
	if err != nil {
		return reobtain("check cert error")
	}
	keyPEM, err := os.ReadFile(l.config.ExpandedKeyFile())
	if err != nil {
		// Even a fresh cert is useless without its key (hy2 loads
		// the pair per handshake, sing/xray at inbound creation);
		// previously this returned "no renewal needed" and the
		// node stayed broken until the cert neared expiry.
		return reobtain("read key file error")
	}
	if _, err := certcrypto.ParsePEMPrivateKey(keyPEM); err != nil {
		return reobtain("parse key file error")
	}
	switch action {
	case certOK:
		if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
			return reobtain("cert/key pair mismatch")
		}
		return false, nil
	case certReplace:
		return reobtain("cert domain does not match CertDomain")
	}
	res, err := l.renewCert(certificate.Resource{
		Domain:      l.config.CertDomain,
		Certificate: certPEM,
		PrivateKey:  keyPEM,
	})
	if err != nil {
		return false, err
	}
	if err := l.writeCert(res); err != nil {
		return false, fmt.Errorf("write certificate error: %s", err)
	}
	return true, nil
}

func (l *Lego) CheckCert(file []byte) (bool, error) {
	action, err := l.checkCertAt(file, l.clock())
	return action != certOK, err
}

// checkCertAt decides what the on-disk certificate needs at time
// now. The leaf is the first non-CA certificate in the bundle: a
// fullchain written issuer-first must not have the issuer's expiry
// or domain judged as the leaf's.
func (l *Lego) checkCertAt(file []byte, now time.Time) (certAction, error) {
	bundle, err := certcrypto.ParsePEMBundle(file)
	if err != nil {
		return certOK, err
	}
	var cert *x509.Certificate
	for _, c := range bundle {
		if !c.IsCA {
			cert = c
			break
		}
	}
	if cert == nil {
		return certOK, fmt.Errorf("no leaf certificate in bundle")
	}
	if l.config != nil && l.config.CertDomain != "" && !certCoversDomain(cert, l.config.CertDomain) {
		return certReplace, nil
	}
	if now.Before(cert.NotBefore) {
		return certRenew, nil
	}
	// Renew when expiry is within 30 days (boundary included), so
	// a daily task always has ~30 attempts before clients break.
	if !cert.NotAfter.After(now.Add(30 * 24 * time.Hour)) {
		return certRenew, nil
	}
	return certOK, nil
}

// certCoversDomain reports whether cert is valid for domain. The
// exact SAN check covers a configured wildcard ("*.example.com"),
// which VerifyHostname cannot take as a hostname; VerifyHostname
// covers a wildcard certificate serving a concrete domain.
func certCoversDomain(cert *x509.Certificate, domain string) bool {
	for _, name := range cert.DNSNames {
		if strings.EqualFold(name, domain) {
			return true
		}
	}
	return cert.VerifyHostname(domain) == nil
}

// writeFileAtomic writes via a temp file in the same directory plus
// rename, so a crash or a concurrent reader (hy2 reloads the cert on
// every handshake) never sees a truncated file. The temp file is
// created with the final permissions, which also fixes an existing
// key file that was created world-readable earlier (os.WriteFile's
// perm argument is ignored for existing files).
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	if err := checkPath(path); err != nil {
		return fmt.Errorf("check path error: %s", err)
	}
	tmp, err := os.CreateTemp(pathDir(path), ".v2bx-cert-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	// Flush before rename: without it a power loss can leave the
	// renamed cert/key empty even though the write "succeeded".
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	// Best-effort directory sync so the rename itself is durable.
	if dir, err := os.Open(pathDir(path)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

func pathDir(p string) string {
	if d := path.Dir(p); d != "" {
		return d
	}
	return "."
}

func (l *Lego) writeCert(certificates *certificate.Resource) error {
	if certificates == nil {
		return fmt.Errorf("empty certificate resource")
	}
	// Never touch disk with a pair that does not load: a corrupt
	// ACME response must not replace a working old certificate.
	if _, err := tls.X509KeyPair(certificates.Certificate, certificates.PrivateKey); err != nil {
		return fmt.Errorf("new cert/key pair does not load: %s", err)
	}
	certFile, keyFile := l.config.ExpandedCertFile(), l.config.ExpandedKeyFile()
	oldKey, oldKeyErr := os.ReadFile(keyFile)
	// Key first, then cert: neither order is atomic across two
	// files, but each file is never truncated in place, hy2 falls
	// back to its last good pair during the swap window, and a
	// failed cert write rolls the key back so the on-disk pair
	// still matches for the next restart.
	if err := writeFileAtomic(keyFile, certificates.PrivateKey, 0600); err != nil {
		return err
	}
	if err := writeFileAtomic(certFile, certificates.Certificate, 0644); err != nil {
		if oldKeyErr == nil {
			_ = writeFileAtomic(keyFile, oldKey, 0600)
		} else {
			_ = os.Remove(keyFile)
		}
		return err
	}
	return nil
}

type User struct {
	Email        string                 `json:"Email"`
	Registration *registration.Resource `json:"Registration"`
	key          crypto.PrivateKey
	KeyEncoded   string `json:"Key"`
}

func (u *User) GetEmail() string {
	return u.Email
}
func (u *User) GetRegistration() *registration.Resource {
	return u.Registration
}
func (u *User) GetPrivateKey() crypto.PrivateKey {
	return u.key
}

// registerLegoUser is the ACME account registration; a variable so
// tests can simulate registration without network access.
var registerLegoUser = registerUser

func NewLegoUser(path string, email string) (*User, error) {
	var user User
	if file.IsExist(path) {
		if err := user.Load(path); err != nil {
			// A corrupt account file (crash during the old
			// non-atomic Save, disk damage) used to fail every
			// daily renewal forever. Preserve it for forensics
			// and register a fresh account instead: the account
			// holds no state the certificate depends on.
			backup := fmt.Sprintf("%s.corrupt-%d", path, time.Now().Unix())
			if rerr := os.Rename(path, backup); rerr != nil {
				return nil, fmt.Errorf("load user error: %s (backup failed: %s)", err, rerr)
			}
			user = User{Email: email}
			if err := registerLegoUser(&user, path); err != nil {
				return nil, err
			}
			return &user, nil
		}
		if user.Email != email || user.Registration == nil || user.key == nil {
			// Email changed, or the file was saved before
			// registration completed: lego would fail every
			// Obtain/Renew with a nil registration.
			user.Registration = nil
			user.Email = email
			if err := registerLegoUser(&user, path); err != nil {
				return nil, err
			}
		}
	} else {
		user.Email = email
		if err := registerLegoUser(&user, path); err != nil {
			return nil, err
		}
	}
	return &user, nil
}

func registerUser(user *User, path string) error {
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generate key error: %s", err)
	}
	user.key = privateKey
	c := lego.NewConfig(user)
	client, err := lego.NewClient(c)
	if err != nil {
		return fmt.Errorf("create lego client error: %s", err)
	}
	reg, err := client.Registration.Register(registration.RegisterOptions{TermsOfServiceAgreed: true})
	if err != nil {
		return err
	}
	user.Registration = reg
	err = user.Save(path)
	if err != nil {
		return fmt.Errorf("save user error: %s", err)
	}
	return nil
}

func EncodePrivate(privKey *ecdsa.PrivateKey) (string, error) {
	encoded, err := x509.MarshalECPrivateKey(privKey)
	if err != nil {
		return "", err
	}
	pemEncoded := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: encoded})
	return string(pemEncoded), nil
}
func (u *User) Save(path string) error {
	ecKey, ok := u.key.(*ecdsa.PrivateKey)
	if !ok {
		return fmt.Errorf("user key is not ECDSA")
	}
	encoded, err := EncodePrivate(ecKey)
	if err != nil {
		return err
	}
	u.KeyEncoded = encoded
	defer func() { u.KeyEncoded = "" }()
	data, err := json.Marshal(u)
	if err != nil {
		return fmt.Errorf("marshal json error: %s", err)
	}
	// Contains the account private key: 0600, written atomically.
	// The old O_TRUNC in-place write left a corrupt file (and a
	// permanently failing renewal) if the process died mid-save.
	return writeFileAtomic(path, append(data, '\n'), 0600)
}

func (u *User) DecodePrivate(pemEncodedPriv string) (*ecdsa.PrivateKey, error) {
	blockPriv, _ := pem.Decode([]byte(pemEncodedPriv))
	if blockPriv == nil {
		return nil, fmt.Errorf("decode private key pem error")
	}
	x509EncodedPriv := blockPriv.Bytes
	privateKey, err := x509.ParseECPrivateKey(x509EncodedPriv)
	return privateKey, err
}

func (u *User) Load(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("open file error: %s", err)
	}

	err = json.Unmarshal(data, u)
	if err != nil {
		return fmt.Errorf("unmarshal json error: %s", err)
	}
	u.key, err = u.DecodePrivate(u.KeyEncoded)
	if err != nil {
		return fmt.Errorf("decode private key error: %s", err)
	}
	return nil
}
