package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"homelab-agent/internal/projection"
)

func fixtureTLS(t *testing.T, hostname string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	pk, k, e := ed25519.GenerateKey(nil)
	if e != nil {
		t.Fatal(e)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign}
	root, e := x509.CreateCertificate(rand.Reader, ca, ca, pk, k)
	if e != nil {
		t.Fatal(e)
	}
	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: root}))
	roots, e := pool(caPEM)
	if e != nil {
		t.Fatal("CA")
	}
	if _, e := pool(caPEM + caPEM); e == nil {
		t.Fatal("multiple roots")
	}
	leafPK, leafKey, e := ed25519.GenerateKey(nil)
	if e != nil {
		t.Fatal(e)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, DNSNames: []string{hostname}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if ip := net.ParseIP(hostname); ip != nil {
		leaf.DNSNames = nil
		leaf.IPAddresses = []net.IP{ip}
	}
	der, e := x509.CreateCertificate(rand.Reader, leaf, ca, leafPK, k)
	if e != nil {
		t.Fatal(e)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: leafKey}, roots
}
func sample(id string, ts int64) []byte {
	row := map[string]string{
		"ips":    `"observers":{"ac":true,"ap_total":1,"ap_online":1,"clients":1,"matched":1},"rows":[{"ip":"192.0.2.10","devices":[{"name":"lab","mac":"02:01:02:03:04:05","controller":true,"management":"omit"}]},{"ip":"192.0.2.11","devices":[{"name":"AP","mac":"02:01:02:03:04:06","managed_ap":{"online":true}}]},{"ip":"192.0.2.12","devices":[{"name":"test","mac":"02:01:02:03:04:07","wifi":{"ap":"AP","ip":"192.0.2.12","psk":"omit"},"ha":{"total":2,"available":0,"token":"omit"}}]}]`,
		"nav":    `"groups":[{"id":"lab","title":"Lab","recovery":"omit"}],"services":[{"id":"s1","name":"Demo","category":"lab","url":"https://omit.invalid"}]`,
		"status": `"services":[{"id":"s1","paused":false,"status":"online","target":"omit"}]`,
		"pve":    `"version":1,"hosts":[{"id":"host","name":"Host","cpu":0,"memoryTotal":100,"memoryUsed":50,"secret":"omit"}],"vms":[{"id":"guest","hostId":"host","name":"Guest"}],"interfaces":[{"id":"br1","name":"Bridge","kind":"bridge","hostId":"host"},{"id":"nic1","name":"NIC","hostId":"host","bridgeId":"br1","vmId":"guest"}],"volumes":[{"id":"disk","hostId":"host","name":"Data","kind":"virtual-disk","total":4096}]`,
		"nas":    `"version":1,"hosts":[{"id":"s","name":"Storage"}],"volumes":[{"id":"v","hostId":"s","name":"Data","kind":"volume","total":1024,"used":0,"path":"omit"}],"containers":["omit"]`,
	}[id]
	return []byte(fmt.Sprintf(`{"updated":%d,"token":"omit",%s}`, ts, row))
}
func ticketFixture() string {
	return "hli1_" + base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))
}

func testRoute(id string) (route, error) {
	r, e := target(id)
	if e != nil {
		return route{}, e
	}
	if r.group == "home" {
		r.endpoint = endpoint{"system", "home.example", "192.0.2.1", "443"}
	} else {
		r.endpoint = endpoint{"private", "192.0.2.2", "192.0.2.2", "8443"}
	}
	return r, nil
}
func local(t *testing.T, id, name string, f http.HandlerFunc) client {
	t.Helper()
	route, e := testRoute(id)
	if e != nil {
		t.Fatal("endpoint")
	}
	cert, roots := fixtureTLS(t, name)
	ticket, host, sni := ticketFixture(), route.host+":"+route.port, ""
	if route.group == "home" {
		ticket = ""
		host = route.host
		sni = host
	}
	serve := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.TLS.ServerName != sni || r.Host != host || r.Method != "GET" || r.URL.RequestURI() != route.path || r.Header.Get("X-HomeLab-Read") != ticket || r.ContentLength != 0 {
			t.Error("wrong SNI, host, path or identity")
			w.WriteHeader(403)
			return
		}
		for _, name := range []string{"Authorization", "Cookie", "Origin", "Referer", "X-Forwarded-For", "X-Forwarded-Proto"} {
			if r.Header.Get(name) != "" {
				t.Error("ambient credentials")
			}
		}
		f(w, r)
	})
	// Exercise a full certificate handshake and HTTP exchange in memory.
	// No interfaces, sockets, ambient credentials or external services required.
	return client{route: route, roots: roots, ticket: ticket, dial: func(ctx context.Context, n, s string) (net.Conn, error) {
		if n != "tcp4" || s != route.address+":"+route.port {
			return nil, invalid
		}
		client, peer := net.Pipe()
		go func() {
			defer peer.Close()
			peer.SetDeadline(time.Now().Add(3 * time.Second))
			server := tls.Server(peer, &tls.Config{Certificates: []tls.Certificate{cert}})
			if server.Handshake() != nil {
				return
			}
			req, e := http.ReadRequest(bufio.NewReader(server))
			if e != nil {
				return
			}
			defer req.Body.Close()
			state := server.ConnectionState()
			req.TLS = &state
			rec := httptest.NewRecorder()
			serve.ServeHTTP(rec, req)
			response := rec.Result()
			defer response.Body.Close()
			_ = response.Write(server)
		}()
		return client, nil
	}}
}
func TestInputsTLSAndFiltering(t *testing.T) {
	now := time.Now()
	for _, id := range []string{"ips", "nav", "status", "pve", "nas"} {
		t.Run(id, func(t *testing.T) {
			r, _ := testRoute(id)
			c := local(t, id, r.host, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.Write(sample(id, now.Unix()-10))
			})
			raw, e := c.get(context.Background(), id)
			if e != nil {
				t.Fatal("missing TLS data", e)
			}
			views := extract(id, raw, now)
			for _, k := range ids(id) {
				clean := views[k]
				if len(clean) == 0 || bytes.Contains(clean, []byte("omit")) {
					t.Fatal(k, "missing or unfiltered")
				}
				if k == "ac" && !bytes.Contains(clean, []byte(`"apId":"ap`)) {
					t.Fatal("missing AP")
				}
				second, e := project(k, clean, now)
				if e != nil || !bytes.Equal(second, clean) {
					t.Fatal(k, "projection changed after repeated filtering", e)
				}
				at, ok := projection.SampleTime(k, clean)
				if !ok || at.Unix() != now.Unix()-10 {
					t.Fatal("timestamp rewritten")
				}
				seed := [32]byte{3}
				signed := sign(k, seed, clean)
				pk := ed25519.NewKeyFromSeed(seed[:]).Public().(ed25519.PublicKey)
				if !ed25519.Verify(pk, append([]byte("homelab-projection-v1\x00"+k+"\x00"), clean...), signed[:64]) || ed25519.Verify(pk, domain("ha", clean), signed[:64]) {
					t.Fatal("wrong signature scope")
				}
				if validate(k, clean, at.Add(time.Duration(ttl[k])*time.Second)) == nil {
					t.Fatal("expiry")
				}
			}
		})
	}
}
func TestInputsFailClosed(t *testing.T) {
	now := time.Now()
	for _, id := range []string{"ips", "nav", "status", "pve", "nas"} {
		raw := sample(id, now.Unix())
		for _, sample := range [][]byte{
			sample(id, now.Unix()+1), sample(id, now.Unix()-ttl[id]), append(raw, '{'), bytes.Repeat([]byte{' '}, limit+1),
			bytes.Replace(raw, []byte(`"updated"`), []byte(`"stale":true,"updated"`), 1),
			bytes.Replace(raw, []byte(`"updated"`), []byte(`"Updated":0,"updated"`), 1),
			bytes.Replace(raw, []byte(`"updated"`), []byte(`"updated":1,"updated"`), 1),
			bytes.Replace(raw, []byte(`"updated"`), []byte(`"auth":"denied","updated"`), 1),
		} {
			if len(extract(id, sample, now)) != 0 {
				t.Fatal(id, "stale, future, malformed or unauthorized")
			}
		}
	}
	raw := sample("ips", now.Unix())
	for _, wrong := range [][]byte{
		bytes.Replace(raw, []byte(`"matched":1`), []byte(`"matched":2`), 1),
		bytes.Replace(raw, []byte(`"ap":"AP","ip":"192.0.2.12"`), []byte(`"ap":"AP","ip":"192.0.2.13"`), 1),
		bytes.Replace(raw, []byte(`"controller":true`), []byte(`"controller":false`), 1),
	} {
		out := extract("ips", wrong, now)
		if len(out) != 1 || out["ips"] == nil || out["ac"] != nil {
			t.Fatal("AC must fail independently")
		}
	}
	if _, e := target("ac"); e == nil {
		t.Fatal("no AC direct management route")
	}
	for _, id := range []string{"ha", "devices", "../ips", "https://invalid.example", "version", ""} {
		if _, e := target(id); e == nil {
			t.Fatal("endpoint override")
		}
		if _, e := project(id, raw, now); e == nil {
			t.Fatal("projection override")
		}
	}
	for _, ticket := range []string{"", ticketFixture() + "\n", "Bearer other", strings.Repeat("x", 48)} {
		if validTicket(ticket) {
			t.Fatal("invalid ticket")
		}
	}
}
func TestSettings(t *testing.T) {
	raw, e := os.ReadFile("endpoint.example.json")
	if e != nil {
		t.Fatal(e)
	}
	if s, e := decodeSettings(raw); e != nil || s.interval != 30 || len(s.groups) != 0 {
		t.Fatal("disabled example")
	}
	// Only documentation literals may pass the test policy. The production
	// policy must reject this same example.
	accept := func(raw string) (settings, error) {
		return parseSettings([]byte(raw), netip.MustParsePrefix("192.0.2.0/24").Contains)
	}
	cfg := `{"version":1,"interval":30,"home":{"trust":"system","address":"192.0.2.1","host":"home.example","port":443},"pve":"off","nas":{"trust":"private","address":"192.0.2.2","host":"192.0.2.2","port":8443}}`
	if _, e := decodeSettings([]byte(cfg)); e == nil {
		t.Fatal("non-private target")
	}
	if s, e := accept(cfg); e != nil || len(s.groups) != 2 || s.groups["home"].host != "home.example" || s.groups["nas"].port != "8443" {
		t.Fatal("valid opt-in")
	}
	for _, bad := range [][2]string{
		{"30", "4"}, {"30", "61"}, {"private", "system"}, {"private", "off"}, {"443", "0"}, {"443", "65536"}, {"443", "443.0"},
		{`"version"`, `"url":"x","version"`}, {`"version"`, `"Version"`}, {`"address"`, `"address":"192.0.2.1","address"`},
		{"home.example", "-bad.name"}, {"home.example", "https://bad.example"}, {"home.example", "localhost"}, {"home.example", "other.example/path"}, {"home.example", "a:b"}, {"home.example", "127.0.0.1"}, {"home.example", "192.0.2.2"},
		{"192.0.2.1", "127.0.0.1"}, {"192.0.2.1", "host.example"}, {"192.0.2.1", "::1"}, {"192.0.2.1", "192.000.2.1"},
	} {
		if _, e := accept(strings.Replace(cfg, bad[0], bad[1], 1)); e == nil {
			t.Error("unsafe endpoint", bad)
		}
	}
	reused := strings.ReplaceAll(strings.ReplaceAll(cfg, "192.0.2.2", "192.0.2.1"), "8443", "443")
	if _, e := accept(reused); e == nil {
		t.Fatal("sharing endpoint across trust groups")
	}
}
func TestInputsTLSRejection(t *testing.T) {
	r, _ := testRoute("pve")
	for _, mode := range []string{"wrong-host", "wrong-ca", "redirect", "cookie", "compressed", "denied", "unauthorized", "type", "too-large", "server"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			hostname := r.host
			if mode == "wrong-host" {
				hostname = "example.invalid"
			}
			c := local(t, "pve", hostname, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				switch mode {
				case "redirect":
					http.Redirect(w, r, "/unexpected", 302)
					return
				case "cookie":
					w.Header().Set("Set-Cookie", "fake=1")
				case "compressed":
					w.Header().Set("Content-Encoding", "gzip")
				case "type":
					w.Header().Set("Content-Type", "text/plain")
				case "too-large":
					w.Header().Set("Content-Length", fmt.Sprint(limit+1))
				case "denied":
					w.WriteHeader(403)
					return
				case "unauthorized":
					w.WriteHeader(401)
					return
				case "server":
					w.WriteHeader(503)
					return
				}
				w.Write(sample("pve", time.Now().Unix()))
			})
			if mode == "wrong-ca" {
				c.roots = x509.NewCertPool()
			}
			_, e := c.get(context.Background(), "pve")
			if e == nil || calls.Load() > 1 {
				t.Fatal("accepted unsafe response or retry")
			}
			if (mode == "wrong-host" || mode == "wrong-ca") && (e != revoked || calls.Load() != 0) {
				t.Fatal("TLS identity")
			}
			if (mode == "denied" || mode == "unauthorized") && e != revoked {
				t.Fatal("authentication")
			}
			if mode == "server" && e != retry {
				t.Fatal("outage")
			}
		})
	}
}
func TestInputsRevoke(t *testing.T) {
	r, _ := testRoute("nas")
	var allowed atomic.Bool
	allowed.Store(true)
	var puts, drops, gets atomic.Int32
	c := local(t, "nas", r.host, func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Write(sample("nas", time.Now().Unix()))
	})
	s := source{routeID: "nas", c: c, interval: time.Hour, valid: allowed.Load,
		put: func(id string, b []byte) error {
			if id != "nas" || !json.Valid(b) {
				t.Error("bad output")
			}
			puts.Add(1)
			allowed.Store(false)
			return nil
		},
		drop: func(id string) error { drops.Add(1); return nil }}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*2)
	defer cancel()
	if s.poll(ctx, true, time.Millisecond) != revoked || gets.Load() != 1 || puts.Load() != 1 || drops.Load() != 1 {
		t.Fatal("credential withdrawal")
	}
}
func TestInputsManifest(t *testing.T) {
	machine := strings.Repeat("a", 64)
	keys := map[string]string{}
	all := []string{"ips", "ac", "nav", "status", "pve", "nas", "ha", "mihomo"}
	for i, id := range all {
		keys[id] = fmt.Sprintf("%064x", i+1)
	}
	raw := func() []byte {
		data, _ := json.Marshal(obj{"version": 1, "machine": machine, "devices": true, "keys": keys})
		return data
	}
	for i, id := range all {
		pk := make(ed25519.PublicKey, 32)
		pk[31] = byte(i + 1)
		if i < 6 {
			if manifest(raw(), machine, id, pk) != nil {
				t.Fatal("coexistence", id)
			}
			continue
		}
		if manifest(raw(), machine, id, pk) == nil || ttl[id] != 0 {
			t.Fatal("foreign key granted", id)
		}
		if _, e := project(id, sample("nav", time.Now().Unix()), time.Now()); e == nil {
			t.Fatal("foreign key ingestion", id)
		}
		if _, e := target(id); e == nil {
			t.Fatal("foreign key endpoint", id)
		}
	}
	pk := make(ed25519.PublicKey, 32)
	pk[31] = 1
	if manifest(raw(), strings.Repeat("b", 64), "ips", pk) == nil {
		t.Fatal("foreign machine")
	}
	keys["unknown"] = fmt.Sprintf("%064x", 33)
	if manifest(raw(), machine, "ips", pk) == nil {
		t.Fatal("unknown publisher")
	}
	delete(keys, "unknown")
	keys["mihomo"] = keys["ips"]
	if manifest(raw(), machine, "ips", pk) == nil {
		t.Fatal("shared key")
	}
}

func TestScopeAndMissingViews(t *testing.T) {
	r, _ := testRoute("pve")
	c := local(t, "pve", r.host, func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") })
	for _, other := range []string{"nas", "ips", "ac", "nav", "ha", "mihomo", "devices", "../pve"} {
		if _, e := c.get(context.Background(), other); e == nil {
			t.Fatal("ticket crossed groups")
		}
	}
	c.ticket = ""
	if _, e := c.get(context.Background(), "pve"); e == nil {
		t.Fatal("missing ticket")
	}
	r, _ = testRoute("ips")
	c = local(t, "ips", r.host, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(bytes.Replace(sample("ips", time.Now().Unix()), []byte(`"matched":1`), []byte(`"matched":2`), 1))
	})
	puts, drops := "", ""
	s := source{routeID: "ips", c: c, valid: func() bool { return true }, put: func(id string, _ []byte) error { puts += id; return nil }, drop: func(id string) error { drops += id; return nil }}
	if e := s.poll(context.Background(), false, time.Second); e == nil || puts != "ips" || drops != "ac" {
		t.Fatal("independent withdrawal", puts, drops)
	}
	puts, drops = "", ""
	s.c.ticket = ticketFixture()
	if e := s.poll(context.Background(), false, time.Second); e == nil || puts != "" || drops != "ipsac" {
		t.Fatal("unexpected ambient ticket", puts, drops)
	}
}
