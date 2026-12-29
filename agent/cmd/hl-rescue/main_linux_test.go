package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"homelab-agent/internal/actions"
)

func pair(t *testing.T, usage x509.ExtKeyUsage) ([]byte, []byte, tls.Certificate) {
	t.Helper()
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(int64(usage)), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage}}
	der, e := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if e != nil {
		t.Fatal(e)
	}
	secret, e := x509.MarshalPKCS8PrivateKey(key)
	if e != nil {
		t.Fatal(e)
	}
	pub := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	sec := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: secret})
	cert, e := tls.X509KeyPair(pub, sec)
	if e != nil {
		t.Fatal(e)
	}
	return pub, sec, cert
}
func TestRescueIdentityAndReplay(t *testing.T) {
	dir := t.TempDir()
	srv, key, _ := pair(t, x509.ExtKeyUsageServerAuth)
	pub, _, client := pair(t, x509.ExtKeyUsageClientAuth)
	for name, data := range map[string][]byte{"server.crt": srv, "server.key": key, "client.crt": pub} {
		if e := os.WriteFile(filepath.Join(dir, name), data, 0600); e != nil {
			t.Fatal(e)
		}
	}
	conf, pin, e := loadTLS(dir)
	if e != nil {
		t.Fatal(e)
	}
	var count atomic.Int32
	token := strings.Repeat("a", 32)
	g := &gate{source: "127.0.0.1", host: "192.0.2.10:4443", client: pin, plan: actions.Plan{Token: token, Expires: time.Now().Add(time.Minute)}, undo: func(context.Context) error { count.Add(1); return nil }, done: make(chan error, 1)}
	s := httptest.NewUnstartedServer(g)
	s.TLS = conf
	s.StartTLS()
	defer s.Close()
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(srv)
	config := &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}
	request := func(cfg *tls.Config, host, value string, forward bool) int {
		c := http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}}
		req, _ := http.NewRequest(http.MethodPost, s.URL+"/undo", nil)
		req.Host = host
		req.Header.Set("X-HL-Undo", value)
		if forward {
			req.Header.Set("X-Forwarded-For", "127.0.0.1")
		}
		res, err := c.Do(req)
		if err != nil {
			return 0
		}
		defer res.Body.Close()
		return res.StatusCode
	}
	if request(config, g.host, token, false) != 0 {
		t.Fatal("anonymous TLS")
	}
	cfg := config.Clone()
	cfg.Certificates = []tls.Certificate{client}
	if request(cfg, "bad.example", token, false) != 403 || request(cfg, g.host, "bad", false) != 403 || request(cfg, g.host, token, true) != 403 || count.Load() != 0 {
		t.Fatal("forged request")
	}
	if request(cfg, g.host, token, false) != 204 || request(cfg, g.host, token, false) != 403 || count.Load() != 1 {
		t.Fatal("expected one undo")
	}
	if private("0.0.0.0") || private("127.0.0.1") || private("2001:db8::1") || private("203.0.113.25") {
		t.Fatal("invalid bind address")
	}
	if e := os.Chmod(filepath.Join(dir, "server.key"), 0644); e != nil {
		t.Fatal(e)
	}
	if _, _, e := loadTLS(dir); e == nil {
		t.Fatal("unprotected key")
	}
}
