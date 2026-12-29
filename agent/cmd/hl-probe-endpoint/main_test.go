package main

import (
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestEndpointConfiguration(t *testing.T) {
	cfg := endpointConfig{Listen: "192.0.2.10:443", Host: "probe.example", Allow: []string{"198.51.100.20"}}
	if _, err := cfg.endpointPolicy(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*endpointConfig){
		func(c *endpointConfig) { c.Listen = "" }, func(c *endpointConfig) { c.Listen = ":443" },
		func(c *endpointConfig) { c.Listen = "0.0.0.0:443" }, func(c *endpointConfig) { c.Listen = "192.0.2.10:80" },
		func(c *endpointConfig) { c.Allow = nil }, func(c *endpointConfig) { c.Allow = []string{"0.0.0.0/0"} },
		func(c *endpointConfig) { c.Allow = []string{"*"} }, func(c *endpointConfig) { c.Allow = []string{"192.0.2.1", "192.0.2.1"} },
		func(c *endpointConfig) { c.Host = "*.example" }, func(c *endpointConfig) { c.Host = "test.example/path" },
	} {
		c := cfg
		change(&c)
		if _, err := c.endpointPolicy(); err == nil {
			t.Fatal("accepted unrestricted configuration")
		}
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if !endpointPrivateFile(path) || runProbeEndpoint(path) == nil {
		t.Fatal("empty config")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if endpointPrivateFile(path) {
		t.Fatal("public file")
	}
}

type endpointFixture struct {
	address string
	roots   *x509.CertPool
	policy  *probeEndpoint
}

func endpointTestServer(t *testing.T, allowed string) endpointFixture {
	t.Helper()
	// Obtain Go's built-in example.com certificate, with no public dial.
	tmp := httptest.NewTLSServer(nil)
	cert := tmp.TLS.Certificates[0]
	roots := x509.NewCertPool()
	roots.AddCert(tmp.Certificate())
	tmp.Close()
	config := endpointConfig{Listen: "127.0.0.1:443", Host: "example.com", Allow: []string{allowed}}
	e, err := config.endpointPolicy()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := e.endpointServer(cert)
	done := make(chan error, 1)
	go func() { done <- srv.ServeTLS(&endpointListener{ln, e, make(chan struct{}, 4)}, "", "") }()
	t.Cleanup(func() {
		srv.Close()
		if err := <-done; err != http.ErrServerClosed {
			t.Error(err)
		}
	})
	return endpointFixture{"https://" + ln.Addr().String(), roots, e}
}
func (f endpointFixture) client(t *testing.T, sni string) *http.Client {
	t.Helper()
	tr := &http.Transport{TLSClientConfig: &tls.Config{ServerName: sni, RootCAs: f.roots}, DisableCompression: true}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 3 * time.Second}
}

func (f endpointFixture) request(t *testing.T, method, path string, n int) *http.Request {
	t.Helper()
	r, err := http.NewRequest(method, f.address+path, bytes.NewReader(make([]byte, n)))
	if err != nil {
		t.Fatal(err)
	}
	r.Host = "example.com"
	r.Header.Set("X-Probe-Nonce", rand.Text())
	r.Header.Set("X-Forwarded-For", "198.51.100.9")
	if method == "POST" {
		r.Header.Set("Content-Type", "application/octet-stream")
	}
	return r
}
func endpointCheck(t *testing.T, c *http.Client, r *http.Request, want int) {
	t.Helper()
	res, err := c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != want {
		t.Fatalf("%s: got %d want %d", r.Method, res.StatusCode, want)
	}
	if want >= 400 {
		return
	}
	h := res.Header
	if h.Get("X-Probe-Egress") != "127.0.0.1" || h.Get("X-Probe-Nonce") != r.Header.Get("X-Probe-Nonce") {
		t.Fatal("incorrect peer or nonce")
	}
	if r.Method == "GET" {
		n, err := io.Copy(io.Discard, res.Body)
		if err != nil || n != endpointBytes || res.ContentLength != endpointBytes || h.Get("Content-Type") != "application/octet-stream" || len(res.TransferEncoding) > 0 || h.Get("Content-Encoding") != "" {
			t.Fatal("unexpected payload", n, err)
		}
	}
	if r.Method == "POST" && h.Get("X-Probe-Received") != strconv.Itoa(endpointBytes) {
		t.Fatal("missing receipt")
	}
}

func TestEndpointTLSSequence(t *testing.T) {
	f := endpointTestServer(t, "127.0.0.1")
	a, b := f.client(t, "example.com"), f.client(t, "example.com")
	req := func(method string, n int) *http.Request { return f.request(t, method, "/v1/probe", n) }
	endpointCheck(t, a, req("HEAD", 0), 204)
	endpointCheck(t, b, req("GET", 0), 403) // same source, different connection
	endpointCheck(t, b, req("HEAD", 0), 429)
	endpointCheck(t, a, req("GET", 0), 200)
	endpointCheck(t, a, req("POST", endpointBytes), 204)
	endpointCheck(t, a, req("HEAD", 0), 429)
}

func TestEndpointRejectsUntrustedPeersAndMalformedRequests(t *testing.T) {
	denied := endpointTestServer(t, "198.51.100.9")
	if r, err := denied.client(t, "example.com").Do(denied.request(t, "HEAD", "/v1/probe", 0)); err == nil {
		r.Body.Close()
		t.Fatal("spoofed forwarding header bypassed ACL")
	}
	f := endpointTestServer(t, "127.0.0.1")
	if r, err := f.client(t, "wrong.example").Do(f.request(t, "HEAD", "/v1/probe", 0)); err == nil {
		r.Body.Close()
		t.Fatal("wrong SNI")
	}
	c := f.client(t, "example.com")
	for _, edit := range []func(*http.Request){
		func(r *http.Request) { r.Host = "other.example" },
		func(r *http.Request) { r.URL.RawQuery = "other=1" },
		func(r *http.Request) { r.Header.Del("X-Probe-Nonce") },
		func(r *http.Request) { r.Header.Add("X-Probe-Nonce", rand.Text()) },
		func(r *http.Request) { r.Header.Set("Authorization", "invalid") },
		func(r *http.Request) { r.Method = "POST" },
	} {
		r := f.request(t, "HEAD", "/v1/probe", 0)
		edit(r)
		endpointCheck(t, c, r, 403)
	}
	first := f.request(t, "HEAD", "/v1/probe", 0)
	endpointCheck(t, c, first, 204)
	replay := f.request(t, "GET", "/v1/probe", 0)
	replay.Header.Set("X-Probe-Nonce", first.Header.Get("X-Probe-Nonce"))
	endpointCheck(t, c, replay, 403)
}

func TestEndpointRejectsWrongBodySize(t *testing.T) {
	for _, n := range []int{5, endpointBytes + 1} {
		f := endpointTestServer(t, "127.0.0.1")
		c := f.client(t, "example.com")
		endpointCheck(t, c, f.request(t, "HEAD", "/v1/probe", 0), 204)
		endpointCheck(t, c, f.request(t, "GET", "/v1/probe", 0), 200)
		endpointCheck(t, c, f.request(t, "POST", "/v1/probe", n), 413)
	}
}
