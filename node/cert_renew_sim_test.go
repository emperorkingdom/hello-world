package node

// Simulated ACME renewal path: fake Obtain/Renew + injected clock,
// so the daily renewal task's decisions can be tested without
// waiting 30+ days or talking to a real CA.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/conf"
	vCore "github.com/emperorkingdom/hello-world/core"
	"github.com/go-acme/lego/v4/certificate"
	"github.com/go-acme/lego/v4/registration"
)

var simNow = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

func simKeyPEM(t *testing.T, key *ecdsa.PrivateKey) []byte {
	t.Helper()
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
}

// simPair returns a self-signed cert/key pair for domain.
func simPair(t *testing.T, domain string, notBefore, notAfter time.Time) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: domain},
		DNSNames:     []string{domain},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), simKeyPEM(t, key)
}

func simFreshPair(t *testing.T, domain string) (certPEM, keyPEM []byte) {
	t.Helper()
	return simPair(t, domain, simNow.Add(-time.Hour), simNow.Add(90*24*time.Hour))
}

type simACME struct {
	mu          sync.Mutex
	obtainCalls int
	renewCalls  int
	obtainErr   error
	renewErr    error
	// result pair returned by both calls; generated per test.
	certPEM []byte
	keyPEM  []byte
	// onCall runs inside the fake ACME call (env observation).
	onCall func()
}

func (s *simACME) obtain(req certificate.ObtainRequest) (*certificate.Resource, error) {
	s.mu.Lock()
	s.obtainCalls++
	s.mu.Unlock()
	if s.onCall != nil {
		s.onCall()
	}
	if s.obtainErr != nil {
		return nil, s.obtainErr
	}
	return &certificate.Resource{Domain: req.Domains[0], Certificate: s.certPEM, PrivateKey: s.keyPEM}, nil
}

func (s *simACME) renew(res certificate.Resource) (*certificate.Resource, error) {
	s.mu.Lock()
	s.renewCalls++
	s.mu.Unlock()
	if s.onCall != nil {
		s.onCall()
	}
	if s.renewErr != nil {
		return nil, s.renewErr
	}
	return &certificate.Resource{Domain: res.Domain, Certificate: s.certPEM, PrivateKey: s.keyPEM}, nil
}

// simLego builds a Lego with placeholder paths in a temp dir and a
// fixed clock. The returned config's expanded paths are where files
// must land.
func simLego(t *testing.T, acme *simACME) (*Lego, *conf.CertConfig) {
	t.Helper()
	dir := t.TempDir()
	cfg := &conf.CertConfig{
		CertMode:   "dns",
		CertDomain: "node.example.com",
		Email:      "ops@example.com",
		Provider:   "cloudflare",
		CertFile:   filepath.Join(dir, "{domain}.pem"),
		KeyFile:    filepath.Join(dir, "{domain}.key"),
	}
	newCert, newKey := simFreshPair(t, cfg.CertDomain)
	acme.certPEM, acme.keyPEM = newCert, newKey
	l := &Lego{
		config: cfg,
		now:    func() time.Time { return simNow },
		obtain: acme.obtain,
		renew:  acme.renew,
	}
	return l, cfg
}

func simWritePair(t *testing.T, cfg *conf.CertConfig, certPEM, keyPEM []byte) {
	t.Helper()
	if err := os.WriteFile(cfg.ExpandedCertFile(), certPEM, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.ExpandedKeyFile(), keyPEM, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestCheckCertAtBoundaries(t *testing.T) {
	l, _ := simLego(t, &simACME{})
	cases := []struct {
		name      string
		domain    string
		notBefore time.Time
		notAfter  time.Time
		want      certAction
	}{
		{"31 days left", "node.example.com", simNow.Add(-time.Hour), simNow.Add(31 * 24 * time.Hour), certOK},
		{"exactly 30 days", "node.example.com", simNow.Add(-time.Hour), simNow.Add(30 * 24 * time.Hour), certRenew},
		{"29 days left", "node.example.com", simNow.Add(-time.Hour), simNow.Add(29 * 24 * time.Hour), certRenew},
		{"expired yesterday", "node.example.com", simNow.Add(-90 * 24 * time.Hour), simNow.Add(-24 * time.Hour), certRenew},
		{"not yet valid", "node.example.com", simNow.Add(time.Hour), simNow.Add(90 * 24 * time.Hour), certRenew},
		{"wrong domain, fresh", "other.example.com", simNow.Add(-time.Hour), simNow.Add(90 * 24 * time.Hour), certReplace},
		{"wildcard cert covers domain", "*.example.com", simNow.Add(-time.Hour), simNow.Add(90 * 24 * time.Hour), certOK},
	}
	for _, tc := range cases {
		certPEM, _ := simPair(t, tc.domain, tc.notBefore, tc.notAfter)
		got, err := l.checkCertAt(certPEM, simNow)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got != tc.want {
			t.Fatalf("%s: action=%v, want %v", tc.name, got, tc.want)
		}
	}
	// Configured wildcard domain matches its exact SAN.
	l.config.CertDomain = "*.example.com"
	certPEM, _ := simFreshPair(t, "*.example.com")
	if got, err := l.checkCertAt(certPEM, simNow); err != nil || got != certOK {
		t.Fatalf("configured wildcard: action=%v err=%v", got, err)
	}
	// Corrupt PEM is an error (caller re-obtains), never a panic.
	if _, err := l.checkCertAt([]byte("not a cert"), simNow); err == nil {
		t.Fatal("corrupt cert: want error")
	}
}

// A bundle written issuer-first must be judged by the leaf, not the
// CA certificate's expiry/domain.
func TestCheckCertAtIssuerFirstBundle(t *testing.T) {
	l, _ := simLego(t, &simACME{})
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Test CA"},
		NotBefore:             simNow.Add(-time.Hour),
		NotAfter:              simNow.Add(10 * 365 * 24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "node.example.com"},
		DNSNames:     []string{"node.example.com"},
		NotBefore:    simNow.Add(-time.Hour),
		NotAfter:     simNow.Add(10 * 24 * time.Hour), // leaf near expiry
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caTmpl, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	bundle := append(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})...)
	got, err := l.checkCertAt(bundle, simNow)
	if err != nil || got != certRenew {
		t.Fatalf("issuer-first bundle: action=%v err=%v, want renew", got, err)
	}
}

func TestRenewCertFreshNoACME(t *testing.T) {
	acme := &simACME{}
	l, cfg := simLego(t, acme)
	certPEM, keyPEM := simFreshPair(t, cfg.CertDomain)
	simWritePair(t, cfg, certPEM, keyPEM)
	changed, err := l.RenewCert()
	if err != nil || changed {
		t.Fatalf("changed=%v err=%v, want false/nil", changed, err)
	}
	if acme.obtainCalls+acme.renewCalls != 0 {
		t.Fatalf("ACME called for fresh cert: obtain=%d renew=%d", acme.obtainCalls, acme.renewCalls)
	}
}

func TestRenewCertNearExpirySuccess(t *testing.T) {
	acme := &simACME{}
	l, cfg := simLego(t, acme)
	oldCert, oldKey := simPair(t, cfg.CertDomain, simNow.Add(-80*24*time.Hour), simNow.Add(10*24*time.Hour))
	simWritePair(t, cfg, oldCert, oldKey)
	// Pre-existing world-readable key must be tightened by renewal.
	if err := os.Chmod(cfg.ExpandedKeyFile(), 0644); err != nil {
		t.Fatal(err)
	}
	changed, err := l.RenewCert()
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v, want true/nil", changed, err)
	}
	if acme.renewCalls != 1 || acme.obtainCalls != 0 {
		t.Fatalf("obtain=%d renew=%d, want 0/1", acme.obtainCalls, acme.renewCalls)
	}
	if _, err := tls.LoadX509KeyPair(cfg.ExpandedCertFile(), cfg.ExpandedKeyFile()); err != nil {
		t.Fatalf("renewed pair does not load: %v", err)
	}
	gotCert, _ := os.ReadFile(cfg.ExpandedCertFile())
	if string(gotCert) != string(acme.certPEM) {
		t.Fatal("cert file was not replaced with the renewed cert")
	}
	if info, _ := os.Stat(cfg.ExpandedKeyFile()); info.Mode().Perm() != 0600 {
		t.Fatalf("key perm=%o, want 600", info.Mode().Perm())
	}
	if info, _ := os.Stat(cfg.ExpandedCertFile()); info.Mode().Perm() != 0644 {
		t.Fatalf("cert perm=%o, want 644", info.Mode().Perm())
	}
	// Placeholder must be expanded, never a literal "{domain}" file.
	if _, err := os.Stat(filepath.Join(filepath.Dir(cfg.ExpandedCertFile()), "{domain}.pem")); !os.IsNotExist(err) {
		t.Fatal("literal {domain} file created")
	}
}

func TestRenewCertFailureKeepsOldPair(t *testing.T) {
	acme := &simACME{renewErr: errors.New("acme unreachable")}
	l, cfg := simLego(t, acme)
	oldCert, oldKey := simPair(t, cfg.CertDomain, simNow.Add(-80*24*time.Hour), simNow.Add(10*24*time.Hour))
	simWritePair(t, cfg, oldCert, oldKey)
	changed, err := l.RenewCert()
	if err == nil || changed {
		t.Fatalf("changed=%v err=%v, want false/error", changed, err)
	}
	gotCert, _ := os.ReadFile(cfg.ExpandedCertFile())
	gotKey, _ := os.ReadFile(cfg.ExpandedKeyFile())
	if string(gotCert) != string(oldCert) || string(gotKey) != string(oldKey) {
		t.Fatal("failed renewal modified the old pair")
	}
}

// Every broken on-disk state must heal via fresh Obtain, including
// states the old code called "no renewal needed" (fresh cert with
// missing/corrupt/mismatched key, fresh cert for the wrong domain).
func TestRenewCertBrokenStateReobtains(t *testing.T) {
	setup := map[string]func(t *testing.T, cfg *conf.CertConfig){
		"missing cert": func(t *testing.T, cfg *conf.CertConfig) {},
		"corrupt cert": func(t *testing.T, cfg *conf.CertConfig) {
			_, keyPEM := simFreshPair(t, cfg.CertDomain)
			simWritePair(t, cfg, []byte("garbage"), keyPEM)
		},
		"fresh cert, missing key": func(t *testing.T, cfg *conf.CertConfig) {
			certPEM, _ := simFreshPair(t, cfg.CertDomain)
			if err := os.WriteFile(cfg.ExpandedCertFile(), certPEM, 0644); err != nil {
				t.Fatal(err)
			}
		},
		"fresh cert, corrupt key": func(t *testing.T, cfg *conf.CertConfig) {
			certPEM, _ := simFreshPair(t, cfg.CertDomain)
			simWritePair(t, cfg, certPEM, []byte("garbage"))
		},
		"fresh cert, mismatched key": func(t *testing.T, cfg *conf.CertConfig) {
			certPEM, _ := simFreshPair(t, cfg.CertDomain)
			_, otherKey := simFreshPair(t, cfg.CertDomain)
			simWritePair(t, cfg, certPEM, otherKey)
		},
		"fresh cert, wrong domain": func(t *testing.T, cfg *conf.CertConfig) {
			certPEM, keyPEM := simFreshPair(t, "old.example.com")
			simWritePair(t, cfg, certPEM, keyPEM)
		},
	}
	for name, arrange := range setup {
		t.Run(name, func(t *testing.T) {
			acme := &simACME{}
			l, cfg := simLego(t, acme)
			arrange(t, cfg)
			changed, err := l.RenewCert()
			if err != nil || !changed {
				t.Fatalf("changed=%v err=%v, want true/nil", changed, err)
			}
			if acme.obtainCalls != 1 || acme.renewCalls != 0 {
				t.Fatalf("obtain=%d renew=%d, want 1/0", acme.obtainCalls, acme.renewCalls)
			}
			if _, err := tls.LoadX509KeyPair(cfg.ExpandedCertFile(), cfg.ExpandedKeyFile()); err != nil {
				t.Fatalf("healed pair does not load: %v", err)
			}
		})
	}
}

// A mismatched pair from ACME must never reach disk.
func TestWriteCertRejectsMismatchedPair(t *testing.T) {
	acme := &simACME{}
	l, cfg := simLego(t, acme)
	oldCert, oldKey := simPair(t, cfg.CertDomain, simNow.Add(-80*24*time.Hour), simNow.Add(10*24*time.Hour))
	simWritePair(t, cfg, oldCert, oldKey)
	_, otherKey := simFreshPair(t, cfg.CertDomain)
	acme.keyPEM = otherKey // ACME returns cert A + key B
	if changed, err := l.RenewCert(); err == nil || changed {
		t.Fatalf("changed=%v err=%v, want false/error", changed, err)
	}
	gotCert, _ := os.ReadFile(cfg.ExpandedCertFile())
	gotKey, _ := os.ReadFile(cfg.ExpandedKeyFile())
	if string(gotCert) != string(oldCert) || string(gotKey) != string(oldKey) {
		t.Fatal("mismatched ACME pair replaced the old pair")
	}
}

// If the cert write fails after the key was swapped, the old key is
// rolled back so the on-disk pair still matches.
func TestWriteCertRollsBackKeyOnCertWriteFailure(t *testing.T) {
	acme := &simACME{}
	l, cfg := simLego(t, acme)
	oldCert, oldKey := simPair(t, cfg.CertDomain, simNow.Add(-80*24*time.Hour), simNow.Add(10*24*time.Hour))
	if err := os.WriteFile(cfg.ExpandedKeyFile(), oldKey, 0600); err != nil {
		t.Fatal(err)
	}
	// Cert path is a directory: the rename onto it must fail.
	if err := os.Mkdir(cfg.ExpandedCertFile(), 0755); err != nil {
		t.Fatal(err)
	}
	_ = oldCert
	err := l.writeCert(&certificate.Resource{Certificate: acme.certPEM, PrivateKey: acme.keyPEM})
	if err == nil {
		t.Fatal("want write error")
	}
	gotKey, _ := os.ReadFile(cfg.ExpandedKeyFile())
	if string(gotKey) != string(oldKey) {
		t.Fatal("key was not rolled back after cert write failure")
	}
}

func TestRenewCertRejectsBadPathsBeforeACME(t *testing.T) {
	acme := &simACME{}
	l, cfg := simLego(t, acme)
	cfg.KeyFile = cfg.CertFile // same path for both
	if _, err := l.RenewCert(); err == nil {
		t.Fatal("cert==key path: want error")
	}
	cfg.KeyFile = filepath.Join(t.TempDir(), "k.key")
	cfg.CertDomain = ""
	if _, err := l.RenewCert(); err == nil {
		t.Fatal("empty domain: want error")
	}
	if acme.obtainCalls+acme.renewCalls != 0 {
		t.Fatal("ACME called despite invalid config")
	}
}

// DNSEnv must be visible for the whole ACME operation (lazy
// providers read env at Present time), restored afterwards, and
// isolated between concurrent nodes.
func TestDNSEnvIsolationDuringACME(t *testing.T) {
	t.Setenv("SIM_DNS_TOKEN", "ambient")
	mkNode := func(token string, seen *[]string, mu *sync.Mutex) *Lego {
		acme := &simACME{}
		l, cfg := simLego(t, acme)
		cfg.DNSEnv = map[string]string{"SIM_DNS_TOKEN": token}
		acme.onCall = func() {
			first := os.Getenv("SIM_DNS_TOKEN")
			time.Sleep(50 * time.Millisecond) // widen any race window
			second := os.Getenv("SIM_DNS_TOKEN")
			mu.Lock()
			*seen = append(*seen, first+"/"+second)
			mu.Unlock()
		}
		return l
	}
	var mu sync.Mutex
	var seenA, seenB []string
	nodeA := mkNode("token-a", &seenA, &mu)
	nodeB := mkNode("token-b", &seenB, &mu)
	var wg sync.WaitGroup
	for _, l := range []*Lego{nodeA, nodeB} {
		wg.Add(1)
		go func(l *Lego) {
			defer wg.Done()
			if err := l.CreateCert(); err != nil {
				t.Error(err)
			}
		}(l)
	}
	wg.Wait()
	if len(seenA) != 1 || seenA[0] != "token-a/token-a" {
		t.Fatalf("node A saw %v, want its own token throughout", seenA)
	}
	if len(seenB) != 1 || seenB[0] != "token-b/token-b" {
		t.Fatalf("node B saw %v, want its own token throughout", seenB)
	}
	if got := os.Getenv("SIM_DNS_TOKEN"); got != "ambient" {
		t.Fatalf("env leaked after ACME: %q, want ambient restored", got)
	}
	// A node with empty DNSEnv must not inherit a previous node's
	// credentials.
	acme := &simACME{}
	l, _ := simLego(t, acme)
	var seen string
	acme.onCall = func() { seen = os.Getenv("SIM_DNS_TOKEN") }
	if err := l.CreateCert(); err != nil {
		t.Fatal(err)
	}
	if seen != "ambient" {
		t.Fatalf("empty-DNSEnv node saw %q, want ambient", seen)
	}
}

func TestLegoUserSaveAtomicAndRecovery(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "user", "user-ops@example.com.json")
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	u := &User{Email: "ops@example.com", Registration: &registration.Resource{URI: "https://acme.example/acct/1"}, key: key}
	if err := u.Save(path); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0600 {
		t.Fatalf("account file perm=%o, want 600", info.Mode().Perm())
	}
	loaded, err := NewLegoUser(path, "ops@example.com")
	if err != nil || loaded.Registration == nil || loaded.key == nil {
		t.Fatalf("roundtrip load: %+v err=%v", loaded, err)
	}

	// Corrupt account file: preserved aside, fresh registration.
	origRegistrar := registerLegoUser
	defer func() { registerLegoUser = origRegistrar }()
	registrations := 0
	registerLegoUser = func(user *User, p string) error {
		registrations++
		k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		user.key = k
		user.Registration = &registration.Resource{URI: "https://acme.example/acct/2"}
		return user.Save(p)
	}
	if err := os.WriteFile(path, []byte("{corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	recovered, err := NewLegoUser(path, "ops@example.com")
	if err != nil || recovered.Registration == nil {
		t.Fatalf("corrupt recovery: %+v err=%v", recovered, err)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	foundBackup := false
	for _, e := range entries {
		if strings.Contains(e.Name(), ".corrupt-") {
			foundBackup = true
		}
	}
	if !foundBackup {
		t.Fatal("corrupt account file was not preserved aside")
	}
	// Nil registration (saved before registering) also re-registers.
	if err := os.WriteFile(path, []byte(`{"Email":"ops@example.com","Registration":null,"Key":"`+
		strings.ReplaceAll(string(simKeyPEM(t, key)), "\n", "\\n")+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewLegoUser(path, "ops@example.com"); err != nil {
		t.Fatalf("nil-registration recovery: %v", err)
	}
	if registrations != 2 {
		t.Fatalf("registrations=%d, want 2", registrations)
	}
}

// --- renewCertTask reload simulation with a fake core ---

type simCore struct {
	mu       sync.Mutex
	calls    []string
	addErr   error
	usersErr error
}

func (s *simCore) record(c string) { s.mu.Lock(); s.calls = append(s.calls, c); s.mu.Unlock() }
func (s *simCore) Start() error    { return nil }
func (s *simCore) Close() error    { return nil }
func (s *simCore) AddNode(tag string, info *panel.NodeInfo, config *conf.Options) error {
	s.record("AddNode")
	return s.addErr
}
func (s *simCore) DelNode(tag string) error { s.record("DelNode"); return nil }
func (s *simCore) AddUsers(p *vCore.AddUsersParams) (int, error) {
	s.record("AddUsers")
	return len(p.Users), s.usersErr
}
func (s *simCore) GetUserTrafficSlice(tag string, reset bool) ([]panel.UserTraffic, error) {
	return nil, nil
}
func (s *simCore) DelUsers(users []panel.UserInfo, tag string, info *panel.NodeInfo) error {
	s.record("DelUsers")
	return nil
}
func (s *simCore) Protocols() []string { return nil }
func (s *simCore) Type() string        { return "sim" }

func simController(t *testing.T, acme *simACME, core *simCore) (*Controller, *conf.CertConfig) {
	t.Helper()
	l, cfg := simLego(t, acme)
	c := &Controller{
		server:    core,
		apiClient: &panel.Client{},
		tag:       "sim-node",
		info:      &panel.NodeInfo{},
		userList:  []panel.UserInfo{{Id: 1, Uuid: "u1"}},
		Options:   &conf.Options{CertConfig: cfg},
		newLego:   func(*conf.CertConfig) (*Lego, error) { return l, nil },
	}
	return c, cfg
}

func TestRenewCertTaskReloadsAfterRenewal(t *testing.T) {
	acme := &simACME{}
	core := &simCore{}
	c, cfg := simController(t, acme, core)
	oldCert, oldKey := simPair(t, cfg.CertDomain, simNow.Add(-80*24*time.Hour), simNow.Add(10*24*time.Hour))
	simWritePair(t, cfg, oldCert, oldKey)
	if err := c.renewCertTask(); err != nil {
		t.Fatal(err)
	}
	want := []string{"DelNode", "AddNode", "AddUsers"}
	if strings.Join(core.calls, ",") != strings.Join(want, ",") {
		t.Fatalf("core calls=%v, want %v", core.calls, want)
	}
}

func TestRenewCertTaskNoReloadWhenFreshOrFailed(t *testing.T) {
	// Fresh cert: no ACME, no reload.
	acme := &simACME{}
	core := &simCore{}
	c, cfg := simController(t, acme, core)
	certPEM, keyPEM := simFreshPair(t, cfg.CertDomain)
	simWritePair(t, cfg, certPEM, keyPEM)
	if err := c.renewCertTask(); err != nil {
		t.Fatal(err)
	}
	if len(core.calls) != 0 {
		t.Fatalf("fresh cert caused reload: %v", core.calls)
	}
	// Renewal failure: node keeps running on the old cert, no reload.
	acme2 := &simACME{renewErr: errors.New("acme down")}
	core2 := &simCore{}
	c2, cfg2 := simController(t, acme2, core2)
	oldCert, oldKey := simPair(t, cfg2.CertDomain, simNow.Add(-80*24*time.Hour), simNow.Add(10*24*time.Hour))
	simWritePair(t, cfg2, oldCert, oldKey)
	if err := c2.renewCertTask(); err != nil {
		t.Fatal(err)
	}
	if len(core2.calls) != 0 {
		t.Fatalf("failed renewal caused reload: %v", core2.calls)
	}
	gotCert, _ := os.ReadFile(cfg2.ExpandedCertFile())
	if string(gotCert) != string(oldCert) {
		t.Fatal("failed renewal changed the cert on disk")
	}
}

func TestRenewCertTaskAddNodeFailureDoesNotPanic(t *testing.T) {
	acme := &simACME{}
	core := &simCore{addErr: errors.New("bind failed")}
	c, cfg := simController(t, acme, core)
	oldCert, oldKey := simPair(t, cfg.CertDomain, simNow.Add(-80*24*time.Hour), simNow.Add(10*24*time.Hour))
	simWritePair(t, cfg, oldCert, oldKey)
	if err := c.renewCertTask(); err != nil {
		t.Fatal(err)
	}
	// Del happened, Add failed, AddUsers must not run; etag reset
	// (inside renewCertTask) makes the monitor rebuild the node.
	if strings.Join(core.calls, ",") != "DelNode,AddNode" {
		t.Fatalf("core calls=%v", core.calls)
	}
}

// Startup: a corrupt pair is re-obtained synchronously (AddNode
// would otherwise fail before the renewal task exists), while a
// loadable-but-expired pair does not block startup on ACME.
func TestRequestCertStartupRecovery(t *testing.T) {
	acme := &simACME{}
	core := &simCore{}
	c, cfg := simController(t, acme, core)
	_, keyPEM := simFreshPair(t, cfg.CertDomain)
	simWritePair(t, cfg, []byte("garbage"), keyPEM)
	if err := c.requestCert(); err != nil {
		t.Fatal(err)
	}
	if acme.obtainCalls != 1 {
		t.Fatalf("corrupt pair at startup: obtain=%d, want 1", acme.obtainCalls)
	}
	if _, err := tls.LoadX509KeyPair(cfg.ExpandedCertFile(), cfg.ExpandedKeyFile()); err != nil {
		t.Fatalf("pair after startup recovery does not load: %v", err)
	}

	acme2 := &simACME{obtainErr: errors.New("acme down")}
	c2, cfg2 := simController(t, acme2, &simCore{})
	expiredCert, expiredKey := simPair(t, cfg2.CertDomain, simNow.Add(-100*24*time.Hour), simNow.Add(-10*24*time.Hour))
	simWritePair(t, cfg2, expiredCert, expiredKey)
	if err := c2.requestCert(); err != nil {
		t.Fatalf("loadable expired pair must not block startup: %v", err)
	}
	if acme2.obtainCalls != 0 {
		t.Fatal("startup blocked on ACME despite loadable pair")
	}

	// self mode: corrupt pair regenerates locally.
	dir := t.TempDir()
	selfCfg := &conf.CertConfig{
		CertMode:   "self",
		CertDomain: "self.example.com",
		CertFile:   filepath.Join(dir, "c.pem"),
		KeyFile:    filepath.Join(dir, "c.key"),
	}
	if err := os.WriteFile(selfCfg.CertFile, []byte("garbage"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(selfCfg.KeyFile, []byte("garbage"), 0600); err != nil {
		t.Fatal(err)
	}
	c3 := &Controller{tag: "self-node", Options: &conf.Options{CertConfig: selfCfg}}
	if err := c3.requestCert(); err != nil {
		t.Fatal(err)
	}
	if _, err := tls.LoadX509KeyPair(selfCfg.CertFile, selfCfg.KeyFile); err != nil {
		t.Fatalf("regenerated self pair does not load: %v", err)
	}
}
