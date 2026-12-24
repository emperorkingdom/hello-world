package node

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"strings"
	"time"

	"github.com/emperorkingdom/hello-world/common/file"
	"github.com/emperorkingdom/hello-world/conf"
	vCore "github.com/emperorkingdom/hello-world/core"
	log "github.com/sirupsen/logrus"
)

func (c *Controller) lego() (*Lego, error) {
	if c.newLego != nil {
		return c.newLego(c.CertConfig)
	}
	return NewLego(c.CertConfig)
}

func (c *Controller) renewCertTask() error {
	if !c.renewMu.TryLock() {
		return nil
	}
	defer c.renewMu.Unlock()
	c.mu.Lock()
	tag := c.tag
	c.mu.Unlock()
	if c.CertConfig == nil {
		return nil
	}
	l, err := c.lego()
	if err != nil {
		log.WithField("tag", tag).Error("new lego error: ", err)
		return nil
	}
	changed, err := l.RenewCert()
	if err != nil {
		// Daily task: the next run retries. Log at error level so a
		// persistently failing renewal is visible before expiry.
		log.WithField("tag", tag).Error("renew cert error: ", err)
		return nil
	}
	if !changed {
		return nil
	}
	log.WithField("tag", tag).Info("cert renewed, reloading node")
	// sing/xray read the certificate only when the inbound is
	// created, so without a reload the renewed cert would never be
	// served and clients would start failing at the old expiry.
	// (The hy2 core reloads per handshake; a reload there is a
	// brief reconnect once per renewal cycle.)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.info == nil {
		return nil
	}
	c.drainTrafficToPending()
	if err := c.server.DelNode(c.tag); err != nil {
		log.WithField("tag", c.tag).Error("reload after cert renew: delete node failed: ", err)
		c.rebuildPending = true
		c.apiClient.ResetNodeEtag()
		return nil
	}
	if err := c.server.AddNode(c.tag, c.info, c.Options); err != nil {
		log.WithField("tag", c.tag).Error("reload after cert renew: add node failed: ", err)
		c.rebuildPending = true
		c.apiClient.ResetNodeEtag()
		return nil
	}
	if _, err := c.server.AddUsers(&vCore.AddUsersParams{
		Tag:      c.tag,
		Users:    c.userList,
		NodeInfo: c.info,
	}); err != nil {
		log.WithField("tag", c.tag).Error("reload after cert renew: add users failed: ", err)
		// ResetNodeEtag, not ResetUserEtag: the rebuilt inbound has
		// zero users, but c.userList already matches the panel, so
		// a user-list refetch diffs to nothing and never re-adds
		// them. Forcing a node reload re-adds the full list.
		c.rebuildPending = true
		c.apiClient.ResetNodeEtag()
	}
	return nil
}

func (c *Controller) requestCert() error {
	if c.CertConfig == nil {
		// "CertConfig": null in the config file.
		return fmt.Errorf("the CertConfig is not vail")
	}
	if c.CertConfig.ExpandedCertFile() != "" &&
		c.CertConfig.ExpandedCertFile() == c.CertConfig.ExpandedKeyFile() {
		return fmt.Errorf("cert file and key file are the same path: %s", c.CertConfig.ExpandedCertFile())
	}
	switch c.CertConfig.CertMode {
	case "":
		// requestCert is only called for Security==Tls nodes, so
		// this means a TLS node with no CertConfig at all: it will
		// serve PLAINTEXT. Almost certainly a forgotten config.
		log.WithField("tag", c.tag).Error("CertConfig not set for TLS node: serving PLAINTEXT (set CertMode file/dns/http/self, or explicit none + AllowPlaintext if behind CDN)")
	case "none":
		if !c.CertConfig.AllowPlaintext {
			log.WithField("tag", c.tag).Warn("CertMode none on TLS node: serving plaintext (CDN/reverse-proxy termination? set AllowPlaintext to silence)")
		}
	case "file":
		if c.CertConfig.CertFile == "" || c.CertConfig.KeyFile == "" {
			return fmt.Errorf("cert file path or key file path not exist")
		}
	case "dns", "http":
		if c.CertConfig.CertFile == "" || c.CertConfig.KeyFile == "" {
			return fmt.Errorf("cert file path or key file path not exist")
		}
		if certPairLoadable(c.CertConfig) {
			// Loadable (even if expired or for another domain):
			// start now and let the daily renewal task, which
			// runs immediately, replace it and reload. Blocking
			// startup on ACME reachability would take a node
			// that skip-verify clients can still use fully down.
			return nil
		}
		// Missing or corrupt/mismatched pair: AddNode would fail
		// and the renewal task would never start, so obtain a
		// fresh certificate synchronously. This is the only
		// recovery path for on-disk corruption at startup.
		l, err := c.lego()
		if err != nil {
			return fmt.Errorf("create lego object error: %s", err)
		}
		err = l.CreateCert()
		if err != nil {
			return fmt.Errorf("create lego cert error: %s", err)
		}
	case "self":
		if c.CertConfig.CertFile == "" || c.CertConfig.KeyFile == "" {
			return fmt.Errorf("cert file path or key file path not exist")
		}
		if certPairLoadable(c.CertConfig) {
			return nil
		}
		err := generateSelfSslCertificate(
			c.CertConfig.CertDomain,
			c.CertConfig.ExpandedCertFile(),
			c.CertConfig.ExpandedKeyFile())
		if err != nil {
			return fmt.Errorf("generate self cert error: %s", err)
		}
	default:
		return fmt.Errorf("unsupported certmode: %s", c.CertConfig.CertMode)
	}
	return nil
}

// certPairLoadable reports whether the configured cert/key files
// exist and form a usable pair. Existence alone is not enough: a
// truncated or mismatched pair passes IsExist and then fails
// AddNode, before any renewal task exists to heal it.
func certPairLoadable(cfg *conf.CertConfig) bool {
	if !file.IsExist(cfg.ExpandedCertFile()) || !file.IsExist(cfg.ExpandedKeyFile()) {
		return false
	}
	_, err := tls.LoadX509KeyPair(cfg.ExpandedCertFile(), cfg.ExpandedKeyFile())
	return err == nil
}

func generateSelfSslCertificate(domain, certPath, keyPath string) error {
	domain = strings.TrimSpace(domain)
	if domain == "" {
		return fmt.Errorf("cert domain is empty: set CertDomain for CertMode self")
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	// Random serial: Unix-second serials collide when a cert is
	// regenerated within the same second, and some clients cache
	// by issuer+serial.
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		Version:      3,
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName: domain,
		},
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		// Backdate an hour: a client whose clock is slightly
		// behind the server otherwise rejects the fresh cert as
		// not yet valid.
		NotBefore: now.Add(-time.Hour),
		NotAfter:  now.AddDate(30, 0, 0),
	}
	if ip := net.ParseIP(strings.Trim(domain, "[]")); ip != nil {
		// IP-literal domain (incl. IPv6): verifying clients look
		// for an IP SAN, a DNS SAN containing the literal never
		// matches.
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{domain}
	}
	cert, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert})
	// PKCS#1 bytes need the RSA label; "EC PRIVATE KEY" made some
	// parsers reject the key. Private key file is 0600, written
	// atomically (also creates the parent directory and fixes the
	// permissions of a pre-existing world-readable key file).
	keyPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
	if err := writeFileAtomic(keyPath, keyPEM, 0600); err != nil {
		return err
	}
	return writeFileAtomic(certPath, certPEM, 0644)
}
