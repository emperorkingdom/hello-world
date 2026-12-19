package node

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"path"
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
}

func NewLego(config *conf.CertConfig) (*Lego, error) {
	user, err := NewLegoUser(path.Join(path.Dir(config.ExpandedCertFile()),
		"user",
		fmt.Sprintf("user-%s.json", config.Email)),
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
// reused the previous node's credentials). Providers capture
// credentials at construction, so snapshot+restore around construction
// is safe (except exec provider scripts, which inherit process env at
// Present time: put credentials in the script/wrapper there).
var dnsEnvMu sync.Mutex

func constructDNSProvider(name string, env map[string]string) (interface {
	Present(domain, token, keyAuth string) error
	CleanUp(domain, token, keyAuth string) error
}, error) {
	dnsEnvMu.Lock()
	defer dnsEnvMu.Unlock()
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
	defer restore()
	return dns.NewDNSChallengeProviderByName(name)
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

func (l *Lego) CreateCert() (err error) {
	request := certificate.ObtainRequest{
		Domains: []string{l.config.CertDomain},
		Bundle:  true,
	}
	certificates, err := l.client.Certificate.Obtain(request)
	if err != nil {
		return fmt.Errorf("obtain certificate error: %s", err)
	}
	err = l.writeCert(certificates)
	if err != nil {
		return fmt.Errorf("write certificate error: %s", err)
	}
	return nil
}

// RenewCert renews the certificate if it expires within 30 days and
// reports whether the files on disk changed (the caller must reload
// the node then; sing/xray only read the cert at inbound creation).
// A missing or corrupt cert/key falls back to a fresh Obtain instead
// of failing every daily retry forever.
func (l *Lego) RenewCert() (bool, error) {
	file, err := os.ReadFile(l.config.ExpandedCertFile())
	if err != nil {
		if err := l.CreateCert(); err != nil {
			return false, fmt.Errorf("read cert file error, re-obtain failed: %s", err)
		}
		return true, nil
	}
	need, err := l.CheckCert(file)
	if err != nil {
		if err := l.CreateCert(); err != nil {
			return false, fmt.Errorf("check cert error, re-obtain failed: %s", err)
		}
		return true, nil
	}
	if !need {
		return false, nil
	}
	// Renew needs the existing private key; without it lego fails.
	keyPEM, err := os.ReadFile(l.config.ExpandedKeyFile())
	if err != nil {
		if err := l.CreateCert(); err != nil {
			return false, fmt.Errorf("read key file error, re-obtain failed: %s", err)
		}
		return true, nil
	}
	res, err := l.client.Certificate.Renew(certificate.Resource{
		Domain:      l.config.CertDomain,
		Certificate: file,
		PrivateKey:  keyPEM,
	}, true, false, "")
	if err != nil {
		return false, err
	}
	err = l.writeCert(res)
	if err != nil {
		return false, fmt.Errorf("write certificate error: %s", err)
	}
	return true, nil
}

func (l *Lego) CheckCert(file []byte) (bool, error) {
	cert, err := certcrypto.ParsePEMCertificate(file)
	if err != nil {
		return false, err
	}
	notAfter := int(time.Until(cert.NotAfter).Hours() / 24.0)
	if notAfter > 30 {
		return false, nil
	}
	return true, nil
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
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func pathDir(p string) string {
	if d := path.Dir(p); d != "" {
		return d
	}
	return "."
}

func (l *Lego) writeCert(certificates *certificate.Resource) error {
	// Key first, then cert: if the second rename fails the old cert
	// still pairs with... neither order is fully atomic across two
	// files, but each file is never truncated in place.
	if err := writeFileAtomic(l.config.ExpandedKeyFile(), certificates.PrivateKey, 0600); err != nil {
		return err
	}
	return writeFileAtomic(l.config.ExpandedCertFile(), certificates.Certificate, 0644)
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

func NewLegoUser(path string, email string) (*User, error) {
	var user User
	if file.IsExist(path) {
		err := user.Load(path)
		if err != nil {
			return nil, err
		}
		if user.Email != email {
			user.Registration = nil
			user.Email = email
			err := registerUser(&user, path)
			if err != nil {
				return nil, err
			}
		}
	} else {
		user.Email = email
		err := registerUser(&user, path)
		if err != nil {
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
	err := checkPath(path)
	if err != nil {
		return fmt.Errorf("check path error: %s", err)
	}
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
	// Contains the account private key: 0600. Chmod explicitly:
	// OpenFile's perm is ignored when the file already exists with
	// looser permissions.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Chmod(0600); err != nil {
		return err
	}
	if err := json.NewEncoder(f).Encode(u); err != nil {
		return fmt.Errorf("marshal json error: %s", err)
	}
	return nil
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
