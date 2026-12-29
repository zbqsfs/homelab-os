package managed

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"homelab-agent/internal/containerbridge"
)

// A memory-only TLS connection runs the real HTTP client and NAS handler.
// No OS listener, outbound dial, Docker process, or test-only production URL.
type memoryListener struct {
	queue chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (m *memoryListener) Accept() (net.Conn, error) {
	select {
	case conn := <-m.queue:
		return conn, nil
	case <-m.done:
		return nil, net.ErrClosed
	}
}
func (m *memoryListener) Close() error { m.once.Do(func() { close(m.done) }); return nil }
func (m *memoryListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.ParseIP("192.0.2.41"), Port: 9443}
}

type nasConn struct{ net.Conn }

func (n nasConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.ParseIP("192.0.2.42"), Port: 41000}
}
func (m *memoryListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case m.queue <- nasConn{server}:
		return client, nil
	case <-ctx.Done():
		client.Close()
		server.Close()
		return nil, ctx.Err()
	}
}

type nasFixture struct {
	running  bool
	revision int
}

func (d *nasFixture) Inspect(_ context.Context, id string) ([]byte, error) {
	status := "exited"
	if d.running {
		status = "running"
	}
	return fmt.Appendf(nil, `{"id":%q,"label":"noncritical","status":%q,"started":"2026-01-01T10:00:00Z","finished":"2026-01-01T10:00:01Z","restartCount":%d,"privileged":false,"autoRemove":false,"restartPolicy":"no"}`, id, status, d.revision), nil
}
func (d *nasFixture) SetRunning(_ context.Context, _ string, running bool) error {
	d.running = running
	d.revision++
	return nil
}
func TestNASBridgeTLSAgreement(t *testing.T) {
	x := example("nas")
	x.Port = 9443
	t.Setenv(x.Credential, strings.Repeat("test", 12))
	cfg := containerbridge.Config{Host: x.Host, Port: x.Port, Address: x.Address, Client: "192.0.2.42", Containers: []string{x.ID}}
	handler, err := containerbridge.New(cfg, &nasFixture{})
	if err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	def := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{x.Host}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, def, def, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	m := &memoryListener{queue: make(chan net.Conn), done: make(chan struct{})}
	server := &http.Server{Handler: handler, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}}
	finished := make(chan error, 1)
	go func() { finished <- server.ServeTLS(m, "", "") }()
	defer func() {
		server.Close()
		if err := <-finished; err != http.ErrServerClosed {
			t.Error(err)
		}
	}()
	s, err := x.session()
	if err != nil {
		t.Fatal(err)
	}
	tr := s.rt.(*http.Transport)
	tr.DialContext = m.dial
	tr.TLSClientConfig.RootCAs = x509.NewCertPool()
	tr.TLSClientConfig.RootCAs.AddCert(cert)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	initial, err := s.read(ctx)
	if err != nil || initial.value != "stopped" {
		t.Fatal("initial state", err)
	}
	if err := s.change(ctx, "stopped", "running"); err != nil {
		t.Fatal("start", err)
	}
	if err := s.change(ctx, "running", "stopped"); err != nil {
		t.Fatal("rollback", err)
	}
	// The value matches again, but a complete start/stop occurred since GET.
	if err := s.write(ctx, initial, "running"); err != ErrConflict {
		t.Fatal("stale validator", err)
	}
}
