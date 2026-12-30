package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"homelab-agent/internal/projection"
)

const example = "reader.example.invalid"

var now = time.Now().Unix()

func exampleReport() []byte {
	return []byte(fmt.Sprintf(`{"version":1,"updated":%d,"rooms":[{"id":"demo","name":"Demo","presence":false,"lux":0,"updatedAt":%d,"status":"available"}],"bluetooth":[{"id":"tag","name":"Tag","source":"BTHome","roomId":"demo","status":"available","battery":0}]}`, now, now))
}

func TestDisabledAndScope(t *testing.T) {
	var cfg endpoint
	raw, err := os.ReadFile("endpoint.example.json")
	if err != nil || !exact(raw, &cfg) || cfg.active() || cfg.Enabled || cfg.Interval != 30 {
		t.Fatal("unsafe defaults")
	}
	f := &fixture{}
	if run(context.Background(), f, "run", func(context.Context, string, string) (net.Conn, error) {
		t.Fatal("disabled attempted network")
		return nil, nil
	}) == nil {
		t.Fatal("disabled")
	}
	for _, s := range []string{`{"enabled":false,"version":1,"interval":30,"Version":1}`, `{"enabled":true,"enabled":false,"version":1,"interval":30}`, `{"version":1,"interval":30}`, `{"enabled":false,"version":1,"interval":30,"host":null}`} {
		var e endpoint
		if exact([]byte(s), &e) {
			t.Fatal("ambiguous endpoint")
		}
	}
}

func TestStrictReadings(t *testing.T) {
	b := exampleReport()
	at := time.Unix(now, 0)
	clean, err := decodeReport(b, at)
	if err != nil || !bytes.Contains(clean, []byte(`"presence":false`)) || !bytes.Contains(clean, []byte(`"battery":0`)) {
		t.Fatal("lost zero")
	}
	if ts, ok := projection.SampleTime("ha", clean); !ok || ts.Unix() != now {
		t.Fatal("time")
	}
	for _, delta := range []int64{-1, 150} {
		if _, e := decodeReport(b, time.Unix(now+delta, 0)); e == nil {
			t.Fatal("clock")
		}
	}
	for _, v := range [][2]string{
		{`"presence":false`, `"presence":true,"presence":false`},
		{`"presence":false`, `"presence":null`}, {`"lux":0`, `"lux":-1`},
		{`"battery":0`, `"battery":101`}, {`"battery":0`, `"battery":0,"mac":"demo"`},
		{`"version":1`, `"version":1,"other":"test"`}, {`"roomId":"demo"`, `"roomId":"absent"`},
		{`"source":"BTHome"`, `"source":"extra"`}, {`"available"`, `"unavailable"`},
	} {
		if _, e := decodeReport(bytes.Replace(b, []byte(v[0]), []byte(v[1]), 1), at); e == nil {
			t.Fatal("accepted", v[1])
		}
	}
}

type fixture struct {
	id        identity
	files     map[string][]byte
	published []byte
	removed   bool
}

func (f *fixture) close() {}
func (f *fixture) create(name string, value []byte) error {
	if f.files[name] != nil {
		return refused
	}
	f.files[name] = bytes.Clone(value)
	return nil
}
func (f *fixture) secret(name string, n int) ([]byte, error) { return bytes.Clone(f.files[name]), nil }
func (f *fixture) load() (identity, error)                   { return f.id, nil }
func (f *fixture) put(id identity, b []byte) error           { f.published = id.sign(b); return nil }
func (f *fixture) remove(ed25519.PublicKey) error            { f.removed = true; return nil }

func TestBootstrapAndSignature(t *testing.T) {
	f := &fixture{files: map[string][]byte{}}
	for _, pair := range [][2]string{{"init", "public"}, {"ticket-init", "ticket-digest"}} {
		a, e := provision(f, pair[0])
		b, err := provision(f, pair[1])
		if e != nil || err != nil || !digest(a) || a != b {
			t.Fatal("identity")
		}
		if _, e := provision(f, pair[0]); e == nil {
			t.Fatal("overwritten")
		}
	}
	f.id.key = [32]byte(f.files["ha.seed"])
	pub := f.id.public()
	machine := hash([]byte("test"))
	cfg, _ := json.Marshal(map[string]any{"version": 1, "machine": machine, "devices": true, "keys": map[string]string{"ha": hex.EncodeToString(pub), "ips": hash([]byte("other"))}})
	if !paired(cfg, machine, pub) || paired(cfg, hash([]byte("relocated")), pub) {
		t.Fatal("binding")
	}
	signed := f.id.sign(exampleReport())
	if !verify(signed, pub) {
		t.Fatal("signature")
	}
	signed[ed25519.SignatureSize] ^= 1
	if verify(signed, pub) {
		t.Fatal("changed")
	}
}

func generate(t *testing.T) (identity, tls.Certificate) {
	t.Helper()
	start := time.Now().Add(-time.Minute)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: start, NotAfter: start.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: start, NotAfter: start.Add(time.Hour), DNSNames: []string{example}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	rootpub, rootkey, _ := ed25519.GenerateKey(nil)
	serverpub, serverkey, _ := ed25519.GenerateKey(nil)
	root, err := x509.CreateCertificate(rand.Reader, ca, ca, rootpub, rootkey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.CreateCertificate(rand.Reader, leaf, ca, serverpub, rootkey)
	if err != nil {
		t.Fatal(err)
	}
	var network [3]byte
	rand.Read(network[:])
	target := net.IPv4(10, network[0], network[1], network[2]).String()
	id := identity{server: endpoint{Version: 1, Enabled: true, Interval: 30, Host: example, Address: target, Port: 9443, Leaf: hash(cert)},
		roots: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: root}))}
	rand.Read(id.key[:])
	id.token = newTicket(id.key[:])
	return id, tls.Certificate{Certificate: [][]byte{cert}, PrivateKey: serverkey}
}

// TLS over net.Pipe keeps every byte in memory. No listening or outbound socket.
func TestTLS(t *testing.T) {
	valid, cert := generate(t)
	other, _ := generate(t)
	for _, name := range []string{"once", "check", "leaf", "hostname", "roots", "address", "redirect", "denied", "cookie", "limit"} {
		t.Run(name, func(t *testing.T) {
			f := &fixture{id: valid}
			op := "once"
			switch name {
			case "check":
				op = "check"
			case "roots":
				f.id.roots = other.roots
			case "leaf":
				f.id.server.Leaf = other.server.Leaf
			case "hostname":
				f.id.server.Host = "different.invalid"
			case "address":
				f.id.server.Address = "203.0.113.9"
			}
			var count, received atomic.Int32
			dial := func(_ context.Context, network, address string) (net.Conn, error) {
				if count.Add(1) != 1 || network != "tcp4" || address != net.JoinHostPort(valid.server.Address, "9443") {
					return nil, refused
				}
				a, b := net.Pipe()
				b.SetDeadline(time.Now().Add(2 * time.Second))
				go func() {
					defer b.Close()
					conn := tls.Server(b, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
					req, e := http.ReadRequest(bufio.NewReader(conn))
					if e != nil {
						return
					}
					received.Add(1)
					if req.Method != "GET" || req.URL.RequestURI() != resource || req.Host != example+":9443" || req.Header.Get("X-HomeLab-Read") != valid.token || req.Header.Get("Authorization") != "" {
						return
					}
					code, headers := "200 OK", ""
					data := exampleReport()
					switch name {
					case "redirect":
						code = "302 Found"
						headers = "Location: https://other.invalid/\r\n"
					case "denied":
						code = "403 Forbidden"
					case "cookie":
						headers = "Set-Cookie: a=b\r\n"
					case "limit":
						data = bytes.Repeat([]byte("x"), maxPayload+1)
					}
					fmt.Fprintf(conn, "HTTP/1.1 %s\r\nContent-Type: application/json\r\n%sContent-Length: %d\r\nConnection: close\r\n\r\n%s", code, headers, len(data), data)
				}()
				return a, nil
			}
			err := run(context.Background(), f, op, dial)
			switch name {
			case "check":
				if err != nil || count.Load() != 0 {
					t.Fatal("check dialed")
				}
			case "once":
				if err != nil || f.removed || !verify(f.published, valid.public()) {
					t.Fatal("failed publish", err)
				}
			default:
				if !errors.Is(err, refused) || f.published != nil || count.Load() > 1 {
					t.Fatal("rejection")
				}
				if strings.Contains("hostname leaf roots address", name) && received.Load() != 0 {
					t.Fatal("disclosed before verification")
				}
			}
		})
	}
}
