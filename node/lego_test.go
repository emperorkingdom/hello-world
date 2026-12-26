package node

import (
	"log"
	"os"
	"testing"

	"github.com/emperorkingdom/hello-world/conf"
)

func integrationLego(t *testing.T) *Lego {
	t.Helper()
	l, err := NewLego(&conf.CertConfig{
		CertMode:   "dns",
		Email:      "test@test.com",
		CertDomain: "test.test.com",
		Provider:   "cloudflare",
		DNSEnv: map[string]string{
			"CF_DNS_API_TOKEN": "123",
		},
		CertFile: "./cert/1.pem",
		KeyFile:  "./cert/1.key",
	})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestLego_CreateCertByDns(t *testing.T) {
	// Integration test against the real ACME server with a fake
	// Cloudflare token: it can never pass in CI and made the whole
	// node package red. Opt in explicitly with real credentials.
	if os.Getenv("V2BX_LEGO_TEST") == "" {
		t.Skip("set V2BX_LEGO_TEST=1 to run the real ACME integration test")
	}
	err := integrationLego(t).CreateCert()
	if err != nil {
		t.Error(err)
	}
}

func TestLego_RenewCert(t *testing.T) {
	if os.Getenv("V2BX_LEGO_TEST") == "" {
		t.Skip("set V2BX_LEGO_TEST=1 to run the real ACME integration test")
	}
	log.Println(integrationLego(t).RenewCert())
}
