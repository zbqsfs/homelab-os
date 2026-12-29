package observe

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"homelab-agent/internal/auth"
)

func TestProbeModeRequiresSeparateAuthorization(t *testing.T) {
	p := testProfile(t)
	p.Probes = &Probes{LAN: true, AdminClients: p.Clients}
	if p.validProbes() {
		t.Fatal("must never opt in from observe")
	}
	p.Mode = "probe"
	p.Topology = nil // validate re-adds static site declarations
	if err := p.validate(); err != nil {
		t.Fatal(err)
	}
	// Address validation only. No requests in this test.
	good := ProbeTarget{ID: "target", Host: "test.example", Address: "1.2.3.4", Proxy: &BoundProxy{Port: 18080, Egress: "1.2.3.6"}}
	p.Probes.WANEgress = "1.2.3.5"
	p.Probes.Targets = []ProbeTarget{good}
	if !p.validProbes() {
		t.Fatal("invalid fixture")
	}
	for _, change := range []func(*Probes){
		func(c *Probes) { c.AdminClients = nil },
		func(c *Probes) { c.AdminClients = []string{"127.0.0.1"} },
		func(c *Probes) { c.Targets[0].Address = "127.0.0.1" },
		func(c *Probes) { c.Targets[0].Address = "169.254.169.254" },
		func(c *Probes) { c.Targets[0].Address = "192.0.2.12" },
		func(c *Probes) { c.Targets[0].Host = "evil.invalid/path" },
		func(c *Probes) { c.Targets[0].Host = "user@evil.invalid" },
		func(c *Probes) { c.Targets[0].Host = "test.example:444" },
		func(c *Probes) { c.Targets[0].Proxy.Port = 9090 },
		func(c *Probes) { c.Targets[0].Proxy.Egress = c.WANEgress },
		func(c *Probes) { c.Targets = append(c.Targets, good) },
		func(c *Probes) { c.WANEgress = "" },
	} {
		var cfg Probes
		must(t, json.Unmarshal(encoded(t, p.Probes), &cfg))
		change(&cfg)
		q := *p
		q.Probes = &cfg
		if q.validProbes() {
			t.Fatalf("accepted invalid bounds %+v", cfg)
		}
	}
	p.Probes = nil
	if p.validProbes() {
		t.Fatal("probe mode without probes")
	}
}

func TestProbeAuthenticatedLAN(t *testing.T) {
	e := fixture(t)
	a, err := auth.BuildConfig("SyntheticOnly!89", nil)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(e.profile.DataDir, "auth.json"), encoded(t, a), 0600))
	s := handler(e, fstest.MapFS{})
	var cookie *http.Cookie
	var token string
	send := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "https://console.home.example"+path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:2000"
		req.Header.Set("X-Forwarded-For", e.profile.Clients[0])
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set(auth.ProxyHeaderName, a.ProxySecretHex)
		req.Header.Set("Origin", "https://console.home.example")
		req.Header.Set("Content-Type", "application/json")
		if path == probePath+"/upload" {
			req.Header.Set("Content-Type", "application/octet-stream")
		}
		if token != "" {
			req.Header.Set(probeHeader, token)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return rec
	}
	post := func(path, body string) *httptest.ResponseRecorder { return send("POST", probePath+path, body) }
	start := func() *httptest.ResponseRecorder { return post("/start", `{"id":"lan","confirm":true}`) }
	if start().Code != 401 {
		t.Fatal("anonymous probe")
	}
	cookie = send("POST", "/api/v1/auth/login", `{"password":"SyntheticOnly!89"}`).Result().Cookies()[0]
	if start().Code != 403 {
		t.Fatal("observe mode")
	}
	e.profile.Mode = "probe"
	e.profile.Probes = &Probes{LAN: true}
	if start().Code != 403 {
		t.Fatal("no admin scope")
	}
	e.profile.Probes.AdminClients = e.profile.Clients
	ready := e.hist.ready
	e.hist.ready = func() error { return os.ErrPermission }
	if start().Code != 503 {
		t.Fatal("probe during storage failure")
	}
	e.hist.ready = ready
	for _, bad := range []string{`{"id":"lan"}`, `{"id":"other","confirm":true}`, `{"id":"lan","confirm":true,"host":"test.example"}`} {
		if post("/start", bad).Code < 400 {
			t.Fatal("accepted", bad)
		}
	}
	read := func(w *httptest.ResponseRecorder) probeResult {
		if w.Code != 200 {
			t.Fatalf("response %d", w.Code)
		}
		var r probeResult
		must(t, json.Unmarshal(w.Body.Bytes(), &r))
		return r
	}
	token = read(start()).ID
	if token == "" || start().Code != 429 || post("/upload", "small").Code != 413 || send("GET", probePath+"/download", "").Code != 409 {
		t.Fatal("order or budget")
	}
	if r := read(post("/upload", strings.Repeat("x", probeBytes))); r.State != "uploaded" || r.Upload != probeBytes {
		t.Fatal(r)
	}
	got := send("GET", probePath+"/download", "")
	if got.Code != 200 || got.Body.Len() != probeBytes || got.Header().Get("X-Accel-Buffering") != "no" {
		t.Fatal("download")
	}
	if r := read(send("GET", probePath+"/status", "")); r.State != "done" || r.Download != probeBytes || !r.Verified {
		t.Fatal(r)
	}
	if send("GET", probePath+"/download", "").Code != 409 {
		t.Fatal("replayed download")
	}
	s.probes.next = time.Time{}
	token = read(start()).ID
	if read(post("/cancel", "{}")).State != "cancelled" || post("/upload", "").Code != 409 {
		t.Fatal("cancel")
	}
	token = "another"
	if post("/cancel", "{}").Code != 403 {
		t.Fatal("wrong job token")
	}
	// Exercise cancellation through the authenticated API while an outbound
	// operation is in flight. This dialer never opens a socket.
	e.profile.Probes.Targets = []ProbeTarget{{ID: "remote", Host: "example.com", Address: "192.0.2.6"}}
	s.probes.next = time.Time{}
	entered := make(chan struct{})
	s.probes.network.dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	token = read(post("/start", `{"id":"remote","confirm":true}`)).ID
	completed := make(chan *httptest.ResponseRecorder, 1)
	go func() { completed <- post("/run", "{}") }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("did not start")
	}
	if post("/run", "{}").Code != 409 || start().Code != 429 {
		t.Fatal("concurrent operation")
	}
	if post("/cancel", "{}").Code != 200 {
		t.Fatal("cancel request")
	}
	select {
	case got := <-completed:
		if read(got).State != "cancelled" || s.probes.job.busy {
			t.Fatal("cancel did not release slot")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancel did not interrupt request")
	}
}

func TestProbeTLSAndDedicatedTunnel(t *testing.T) {
	// Every TCP connection is explicitly remapped to a loopback fixture.
	// DIRECT and CONNECT observe different synthetic egress identities.
	var hits, tunnels atomic.Int32
	var egress, fail atomic.Value
	egress.Store("192.0.2.5")
	fail.Store("")
	remote := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/v1/probe" || r.Host != "example.com" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected request")
		}
		w.Header().Set("X-Probe-Egress", egress.Load().(string))
		if fail.Load() != "nonce" {
			w.Header().Set("X-Probe-Nonce", r.Header.Get("X-Probe-Nonce"))
		}
		if fail.Load() == "redirect" {
			http.Redirect(w, r, "https://other.invalid/", 302)
			return
		}
		if fail.Load() == "slow" {
			<-r.Context().Done()
			return
		}
		if fail.Load() == "redial" {
			w.Header().Set("Connection", "close")
		}
		switch r.Method {
		case "GET":
			size := probeBytes
			if fail.Load() == "oversized" {
				size++
			}
			w.Header().Set("Content-Length", strconv.Itoa(size))
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write(bytes.Repeat([]byte("x"), size))
		case "POST":
			n, err := io.Copy(io.Discard, r.Body)
			if err != nil || n != probeBytes {
				t.Error("upload failed")
			}
			w.Header().Set("X-Probe-Received", strconv.FormatInt(n, 10))
			w.WriteHeader(204)
		case "HEAD":
			w.WriteHeader(204)
		default:
			t.Error("unexpected method")
		}
	}))
	defer remote.Close()
	tunnel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tunnels.Add(1)
		if r.Method != "CONNECT" || r.Host != "192.0.2.6:443" {
			t.Errorf("bad tunnel destination %s", r.Host)
			w.WriteHeader(403)
			return
		}
		c, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		dest, err := net.DialTimeout("tcp4", remote.Listener.Addr().String(), time.Second)
		if err != nil {
			t.Error(err)
			return
		}
		defer dest.Close()
		io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() { io.Copy(dest, c); dest.Close() }()
		io.Copy(c, dest)
	}))
	defer tunnel.Close()
	n := probeNetwork{roots: x509.NewCertPool()}
	n.roots.AddCert(remote.Certificate())
	n.dial = func(ctx context.Context, network, dst string) (net.Conn, error) {
		var dest string
		switch dst {
		case "192.0.2.6:443":
			dest = remote.Listener.Addr().String()
		case "127.0.0.1:18321":
			dest = tunnel.Listener.Addr().String()
		default:
			t.Errorf("unexpected dial")
			return nil, net.ErrClosed
		}
		return (&net.Dialer{}).DialContext(ctx, network, dest)
	}
	target := ProbeTarget{ID: "test", Host: "example.com", Address: "192.0.2.6"}
	run := func(duration time.Duration, want string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), duration)
		defer cancel()
		var summary probeResult
		got := n.run(ctx, target, "192.0.2.5", &summary)
		if got != want || (want == "done") != summary.Verified {
			t.Fatalf("want %s got %s, result %+v", want, got, summary)
		}
		if want == "done" && (summary.Upload != probeBytes || summary.Download != probeBytes || summary.UploadMbps <= 0 || summary.DownloadMbps <= 0) {
			t.Fatal("incomplete test")
		}
	}
	run(5*time.Second, "done")
	target.Proxy = &BoundProxy{Port: 18321, Egress: "192.0.2.8"}
	run(5*time.Second, "unverified")
	if hits.Load() != 4 || tunnels.Load() != 1 {
		t.Fatal("transferred before verifying route")
	}
	egress.Store("192.0.2.8")
	run(5*time.Second, "done")
	if tunnels.Load() != 2 {
		t.Fatal("tunnel not reused")
	}
	for _, kind := range []string{"redirect", "oversized", "redial", "nonce"} {
		fail.Store(kind)
		want := "failed"
		if kind == "nonce" {
			want = "unverified"
		}
		run(5*time.Second, want)
	}
	fail.Store("slow")
	run(100*time.Millisecond, "timeout")
	fail.Store("")
	n.roots = x509.NewCertPool()
	run(5*time.Second, "failed")
}
