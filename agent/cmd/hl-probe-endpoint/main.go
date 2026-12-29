// Command hl-probe-endpoint is a standalone service for a separately
// authorized measurement host. It never dials another destination.
package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const endpointBytes = 1 << 20
const endpointLifetime = 20 * time.Second
const endpointCooldown = 30 * time.Second

type endpointConfig struct {
	Listen string   `json:"listen"`
	Host   string   `json:"host"`
	Allow  []string `json:"allow"`
	Cert   string   `json:"cert"`
	Key    string   `json:"key"`
}

var endpointDNSLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
var endpointNonce = regexp.MustCompile(`^[A-Z2-7]{26,64}$`)
var errEndpointConfig = errors.New("invalid endpoint configuration")

func endpointIPv4(ip netip.Addr) bool {
	return ip.Is4() && (ip.IsLoopback() || ip.IsGlobalUnicast()) && ip.As4()[0] != 0 && ip.As4()[0] < 224
}

func (c endpointConfig) endpointPolicy() (*probeEndpoint, error) {
	bind, err := netip.ParseAddrPort(c.Listen)
	if err != nil || !endpointIPv4(bind.Addr()) || bind.Port() != 443 || bind.String() != c.Listen ||
		len(c.Allow) < 1 || len(c.Allow) > 8 || len(c.Host) > 253 || !strings.Contains(c.Host, ".") {
		return nil, errEndpointConfig
	}
	if _, err := netip.ParseAddr(c.Host); err == nil {
		return nil, errEndpointConfig
	}
	for _, label := range strings.Split(c.Host, ".") {
		if !endpointDNSLabel.MatchString(label) {
			return nil, errEndpointConfig
		}
	}
	e := &probeEndpoint{host: c.Host, allowed: make(map[netip.Addr]bool)}
	for _, s := range c.Allow {
		ip, err := netip.ParseAddr(s)
		if err != nil || !endpointIPv4(ip) || ip.String() != s || e.allowed[ip] {
			return nil, errEndpointConfig
		}
		e.allowed[ip] = true
	}
	return e, nil
}

// The authorization boundary begins at accept, before any TLS or HTTP work.
type endpointListener struct {
	net.Listener
	policy *probeEndpoint
	slots  chan struct{}
}
type endpointSocket struct {
	net.Conn
	release func()
}

func (c *endpointSocket) Close() error {
	defer c.release()
	return c.Conn.Close()
}
func (l *endpointListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		peer, err := netip.ParseAddrPort(c.RemoteAddr().String())
		if err == nil && l.policy.allowed[peer.Addr()] {
			select {
			case l.slots <- struct{}{}:
				return &endpointSocket{c, sync.OnceFunc(func() { <-l.slots })}, nil
			default:
			}
		}
		_ = c.Close()
	}
}

type probeEndpoint struct {
	host    string
	allowed map[netip.Addr]bool
	mu      sync.Mutex
	next    time.Time
}
type endpointKey struct{}
type endpointSequence struct {
	peer     netip.Addr
	deadline time.Time
	want     string
	seen     map[string]bool
}

func (e *probeEndpoint) endpointServer(cert tls.Certificate) *http.Server {
	p := new(http.Protocols)
	p.SetHTTP1(true)
	return &http.Server{
		Handler:   http.HandlerFunc(e.handleEndpoint),
		Protocols: p,
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12,
			GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
				if hello.ServerName != e.host {
					return nil, errEndpointConfig
				}
				return nil, nil
			}},
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			peer, _ := netip.ParseAddrPort(conn.RemoteAddr().String())
			return context.WithValue(ctx, endpointKey{}, &endpointSequence{peer: peer.Addr(), want: "HEAD", seen: map[string]bool{}})
		},
		ReadHeaderTimeout: 4 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second,
		IdleTimeout: 5 * time.Second, MaxHeaderBytes: 8192, ErrorLog: log.New(io.Discard, "", 0),
		DisableGeneralOptionsHandler: true,
	}
}

func (e *probeEndpoint) endpointReserve(now time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if now.Before(e.next) {
		return false
	}
	e.next = now.Add(endpointCooldown)
	return true
}

func (e *probeEndpoint) handleEndpoint(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "private, no-store, no-transform")
	h.Set("Connection", "close")
	seq, _ := r.Context().Value(endpointKey{}).(*endpointSequence)
	nonce := r.Header.Get("X-Probe-Nonce")
	if seq == nil || !e.allowed[seq.peer] || r.TLS == nil || r.TLS.ServerName != e.host || r.Host != e.host ||
		r.RequestURI != "/v1/probe" || r.Proto != "HTTP/1.1" || r.Method != seq.want ||
		len(r.Header.Values("X-Probe-Nonce")) != 1 || !endpointNonce.MatchString(nonce) || seq.seen[nonce] ||
		len(r.TransferEncoding) != 0 || r.Header.Get("Content-Encoding") != "" ||
		r.Header.Get("Upgrade") != "" || r.Header.Get("Expect") != "" ||
		r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Method == "POST" {
		if r.ContentLength != endpointBytes || r.Header.Get("Content-Type") != "application/octet-stream" {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
	} else if r.ContentLength != 0 || r.Close {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	now := time.Now()
	if r.Method == "HEAD" {
		if !e.endpointReserve(now) {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		seq.deadline = now.Add(endpointLifetime)
	}
	// Each connection has one sequential HTTP/1.1 state machine. A new
	// reservation cannot overlap the previous one's absolute deadline.
	ctl := http.NewResponseController(w)
	deadline := now.Add(10 * time.Second)
	if seq.deadline.Before(deadline) {
		deadline = seq.deadline
	}
	if !now.Before(deadline) || ctl.SetReadDeadline(deadline) != nil || ctl.SetWriteDeadline(deadline) != nil {
		w.WriteHeader(http.StatusRequestTimeout)
		return
	}
	seq.seen[nonce] = true
	h.Set("X-Probe-Egress", seq.peer.String())
	h.Set("X-Probe-Nonce", nonce)
	switch r.Method {
	case "HEAD":
		seq.want = "GET"
		h.Del("Connection")
		w.WriteHeader(http.StatusNoContent)
	case "GET":
		seq.want = ""
		h.Del("Connection")
		h.Set("Content-Type", "application/octet-stream")
		h.Set("Content-Length", strconv.Itoa(endpointBytes))
		if _, err := io.CopyN(w, rand.Reader, endpointBytes); err == nil {
			seq.want = "POST"
		}
	case "POST":
		seq.want = ""
		if _, err := io.CopyN(io.Discard, r.Body, endpointBytes); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		h.Set("X-Probe-Received", strconv.Itoa(endpointBytes))
		w.WriteHeader(http.StatusNoContent)
	}
}

func endpointPrivateFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0077 == 0 && info.Size() <= 65536
}

func runProbeEndpoint(path string) error {
	if !endpointPrivateFile(path) {
		return errEndpointConfig
	}
	f, err := os.Open(path)
	if err != nil {
		return errEndpointConfig
	}
	defer f.Close()
	var cfg endpointConfig
	dec := json.NewDecoder(io.LimitReader(f, 65537))
	dec.DisallowUnknownFields()
	if dec.Decode(&cfg) != nil || dec.Decode(new(any)) != io.EOF || !endpointPrivateFile(cfg.Key) {
		return errEndpointConfig
	}
	policy, err := cfg.endpointPolicy()
	if err != nil {
		return err
	}
	cert, err := tls.LoadX509KeyPair(cfg.Cert, cfg.Key)
	if err != nil || cert.Leaf == nil || cert.Leaf.VerifyHostname(cfg.Host) != nil ||
		time.Now().Before(cert.Leaf.NotBefore) || time.Now().After(cert.Leaf.NotAfter) {
		return errEndpointConfig
	}
	ln, err := net.Listen("tcp4", cfg.Listen)
	if err != nil {
		return err
	}
	return policy.endpointServer(cert).ServeTLS(&endpointListener{ln, policy, make(chan struct{}, 4)}, "", "")
}

func main() {
	path := flag.String("config", "", "private JSON configuration")
	flag.Parse()
	if flag.NArg() != 0 || runProbeEndpoint(*path) != nil {
		fmt.Fprintln(os.Stderr, "probe endpoint unavailable: check private configuration, TLS and binding")
		os.Exit(1)
	}
}
