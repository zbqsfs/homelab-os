package observe

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"homelab-agent/internal/auth"
)

// Run alone in a fresh Linux test process with an empty environment except
// HL_TEST_SOURCES=1 and test runtime settings. The system root pool is cached
// per process. Use a private scratch chroot (no /proc) and loopback-only netns.
// The caller supplies only deploy/observe/{site,observe}.example.json and
// projection/testdata/inputs.json at the same relative paths as fixture_test.
func TestSourcesAcceptance(t *testing.T) {
	sourceScenario(t, 0)
}

// TestSourcesSoak runs alone, with HL_TEST_SOURCES=1 and HL_TEST_SOAK_SECONDS
// set to 150..7200. Add at least 45 seconds to the Go test timeout. The soak
// clock starts only after all 13 sources are represented in the projected view.
func TestSourcesSoak(t *testing.T) {
	raw := os.Getenv("HL_TEST_SOAK_SECONDS")
	if raw == "" {
		t.Skip("requires explicit soak duration")
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds < 150 || seconds > 7200 || strconv.Itoa(seconds) != raw || os.Getenv("HL_TEST_SOURCES") != "1" {
		t.Fatal("requires isolated test opt-in and 150..7200 whole seconds")
	}
	sourceScenario(t, time.Duration(seconds)*time.Second)
}

func sourceScenario(t *testing.T, soak time.Duration) {
	if os.Getenv("HL_TEST_SOURCES") != "1" {
		t.Skip("requires isolated source acceptance environment")
	}
	// devices() opens conntrack directly. Never let this test inspect it.
	if _, err := os.Lstat("/proc"); !os.IsNotExist(err) {
		t.Fatal("requires scratch chroot without /proc")
	}
	p := testProfile(t)
	a, err := auth.BuildConfig("SyntheticOnly!89", nil)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(p.DataDir, "auth.json"), encoded(t, a), 0600))
	raw, err := os.ReadFile("../projection/testdata/inputs.json")
	must(t, err)
	// Move the example's source clocks, lease and connection together.
	now := time.Now().UTC()
	shift := func(seconds int64) string { return strconv.FormatInt(now.Unix()+seconds, 10) }
	raw = []byte(strings.NewReplacer(
		"1767225600", shift(0), "1767225000", shift(-600), "1767229200", shift(3600+int64(soak/time.Second)),
		"1767225599", shift(-1), "1767225590", shift(-10), "1767225500", shift(-100),
		"2025-12-31T23:56:00Z", now.Add(-4*time.Minute).Format(time.RFC3339),
	).Replace(string(raw)))
	var inputs map[string]json.RawMessage
	must(t, json.Unmarshal(raw, &inputs))
	// Deliberately add unpublishable upstream fields.
	inputs["nas"] = []byte(strings.Replace(string(inputs["nas"]), `"name":"book-ui"`, `"name":"book-ui","logs":"private-canary"`, 1))
	inputs["connections"] = []byte(strings.Replace(string(inputs["connections"]), `"network":"tcp"`, `"network":"tcp","host":"private-canary","destinationIP":"203.0.113.250"`, 1))
	for _, key := range []string{"nas", "connections"} {
		if !strings.Contains(string(inputs[key]), "private-canary") {
			t.Fatal("missing privacy fixture")
		}
	}

	// Only the short scenario accelerates the validated public profile.
	// Both scenarios remap addresses in memory to the two test listeners.
	type route struct{ id, host, credential string }
	routes := map[string]route{
		"/api/ips":     {"ips", "nav.home.example", ""},
		"/api/nav":     {"nav", "nav.home.example", ""},
		"/api/status":  {"status", "nav.home.example", ""},
		"/v1/ac":       {"ac", "metrics.home.example", "HL_AC_TOKEN"},
		"/v1/pve":      {"pve", "metrics.home.example", "HL_PVE_TOKEN"},
		"/v1/nas":      {"nas", "metrics.home.example", "HL_NAS_TOKEN"},
		"/v1/ha":       {"ha", "metrics.home.example", "HL_HA_TOKEN"},
		"/version":     {"version", "", "MIHOMO_SECRET"},
		"/configs":     {"configs", "", "MIHOMO_SECRET"},
		"/proxies":     {"proxies", "", "MIHOMO_SECRET"},
		"/connections": {"connections", "", "MIHOMO_SECRET"},
	}
	if len(p.Sources) != 13 || len(sourceIDs) != 13 {
		t.Fatal("expected exactly 13 sources")
	}
	var outage atomic.Bool
	var versionCalls, connectionCalls atomic.Int32
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		row, ok := routes[r.RequestURI]
		want := ""
		if row.credential != "" {
			want = "Bearer synthetic-canary-" + row.credential
		}
		host, _, err := net.SplitHostPort(r.Host)
		if !ok || err != nil || r.Method != http.MethodGet || r.ContentLength != 0 ||
			r.Header.Get("Authorization") != want || len(r.Header.Values("Authorization")) > 1 || r.Header.Get("Cookie") != "" ||
			(row.host == "" && (r.TLS != nil || host != "127.0.0.1")) ||
			(row.host != "" && (r.TLS == nil || r.TLS.ServerName != row.host || host != row.host)) {
			t.Error("unexpected request method, route, TLS identity or authentication")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if row.id == "version" {
			versionCalls.Add(1)
		}
		if outage.Load() {
			switch row.id {
			case "pve":
				http.Redirect(w, r, "/unexpected-redirect", http.StatusFound)
				return
			case "nas":
				io.WriteString(w, "{")
				return
			case "ha":
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			case "version":
				w.WriteHeader(http.StatusForbidden)
				return
			case "status":
				io.WriteString(w, `{"updated":1600000000,"services":[]}`)
				return
			}
		}
		body := string(inputs[row.id])
		if soak > 0 && row.host != "" {
			// Advance seconds and milliseconds timestamps together. Lease
			// start and flow start must remain constant for attribution.
			body = strings.ReplaceAll(body, shift(0), strconv.FormatInt(time.Now().Unix(), 10))
		}
		if row.id == "connections" {
			n := connectionCalls.Add(1)
			body = strings.NewReplacer(`"upload":33123`, fmt.Sprintf(`"upload":%d`, 33123+n*500),
				`"download":640`, fmt.Sprintf(`"download":%d`, 640+n*200)).Replace(body)
		}
		io.WriteString(w, body)
	})
	local := httptest.NewServer(upstream)
	defer local.Close()
	remote := sourceTestTLS(t, upstream)
	defer remote.Close()
	_, port, err := net.SplitHostPort(remote.Listener.Addr().String())
	must(t, err)
	rd, err := newReader(local.URL)
	must(t, err)
	for path, row := range routes {
		s, ok := p.Sources[row.id]
		if !ok || paths[row.id] != path || s.Credential != row.credential || mihomo(row.id) != (row.host == "") {
			t.Fatal("profile route mismatch", row.id)
		}
		if row.host != "" {
			if s.Origin != "https://"+row.host {
				t.Fatal("unexpected sample origin")
			}
			s.Origin += ":" + port
			s.Address = "127.0.0.1"
		}
		if row.credential != "" {
			s.Credential = "HL_TEST_SOURCES_" + row.credential
			t.Setenv(s.Credential, "synthetic-canary-"+row.credential)
		}
		p.Sources[row.id] = s
	}
	reads := make(map[string]*atomic.Int64)
	for id, s := range p.Sources {
		reads[id] = new(atomic.Int64)
		if soak == 0 {
			s.Interval = 1
			p.Sources[id] = s
		}
	}
	// An address pin does not suffice without the correct TLS name.
	bad := p.Sources["ips"]
	bad.Origin = "https://wrong.invalid:" + port
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	_, err = rd.fetch(ctx, "ips", bad)
	cancel()
	if err == nil {
		t.Fatal("wrong TLS name trusted")
	}

	var wan, ledgerCalls atomic.Int32
	rd.command = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		switch bin + " " + strings.Join(args, " ") {
		case "/bin/ubus call network.interface.wan status":
			wan.Add(1)
			return []byte(`{"up":true,"device":"eth7","l3_device":"pppoe-demo","proto":"pppoe"}`), nil
		case "/usr/sbin/nlbw -c json -g mac,ip":
			n := ledgerCalls.Add(1)
			// The second row has the same IP and a different MAC. No bytes
			// from that stale binding may accrue to the current client.
			return []byte(fmt.Sprintf(`{"columns":["mac","ip","rx_bytes","tx_bytes"],"data":[["02:00:00:00:01:21","192.0.2.121",%d,%d],["02:00:00:00:01:99","192.0.2.121",%d,0]]}`, n*200, n*100, n*10000)), nil
		}
		t.Error("unexpected command")
		return nil, invalid
	}
	rd.readFile = func(path string) ([]byte, error) {
		switch path {
		case "/sys/class/net/eth7/ifindex":
			return []byte("7"), nil
		case "/sys/class/net/pppoe-demo/ifindex":
			return []byte("8"), nil
		case "/sys/class/net/eth7/speed":
			return []byte("1000"), nil
		case "/sys/class/net/eth7/statistics/tx_bytes", "/sys/class/net/eth7/statistics/rx_bytes":
			return []byte(strconv.Itoa(1000 * int(wan.Load()))), nil
		case "/sys/class/net/pppoe-demo/statistics/tx_bytes", "/sys/class/net/pppoe-demo/statistics/rx_bytes":
			return []byte(strconv.Itoa(500 * int(wan.Load()))), nil
		}
		t.Error("unexpected counter path")
		return nil, invalid
	}

	h, err := openHistory(p.DataDir, p.RetentionDays, func() error { return nil }, time.Now())
	must(t, err)
	defer h.db.Close()
	e := newEngine(p, h)
	baseline := runtime.NumGoroutine()
	runCtx, stop := context.WithTimeout(t.Context(), soak+30*time.Second)
	var inFlight, started atomic.Int32
	barrier := make(chan struct{})
	read := func(ctx context.Context, id string, s Source) (json.RawMessage, error) {
		if inFlight.Add(1) > 4 {
			t.Error("reader concurrency exceeded four")
		}
		defer inFlight.Add(-1)
		if started.Add(1) == 4 {
			close(barrier)
		}
		select {
		case <-barrier:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		data, err := rd.fetch(ctx, id, s)
		if soak > 0 && ctx.Err() == nil {
			if err != nil {
				t.Error("failed source fetch", id)
			} else {
				reads[id].Add(1)
			}
		}
		return data, err
	}
	done := make(chan error, 1)
	go func() { done <- e.run(runCtx, read) }()
	drained := false
	drain := func() {
		if drained {
			return
		}
		stop()
		if err := <-done; err != nil || inFlight.Load() != 0 {
			t.Error("unclean collection shutdown", err)
		}
		drained = true
	}
	defer drain()
	wait := func(stage string, check func() bool) {
		t.Helper()
		for until := time.Now().Add(8 * time.Second); time.Now().Before(until); {
			e.mu.Lock()
			ok := !e.storageError && check()
			e.mu.Unlock()
			if ok {
				return
			}
			select {
			case <-runCtx.Done():
				t.Fatal("collector stopped", stage)
			case <-time.After(50 * time.Millisecond):
			}
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		for _, x := range e.states {
			t.Log(x.ID, x.Status, x.Reason)
		}
		t.Fatal("missing expected state", stage)
	}
	healthy := func(exceptVersion bool) bool {
		for _, s := range e.states {
			if exceptVersion && s.ID == "version" {
				if s.Status != "denied" {
					return false
				}
			} else if s.Status != "ok" || s.SampledAt == 0 || s.ReceivedAt == 0 || s.ExpiresAt <= s.ReceivedAt {
				return false
			}
		}
		return len(e.states) == 13 && len(e.view.Volumes) == 2 && len(e.view.Rooms) == 3 && len(e.view.Containers) == 4
	}
	if soak > 0 {
		wait("all sources ready", func() bool { return healthy(false) })
		monitorSources(t, e, soak, reads, &inFlight, baseline, a.ProxySecretHex)
		drain()
		checkSourceShutdown(t, e, baseline)
		return
	}
	wait("integrated readings", func() bool {
		l := e.meter.live
		return healthy(false) && l.Upload != nil && l.LogicalUpload != nil && l.ProxyUpload != nil && l.DirectDownload != nil && len(e.meter.traffic) > 0
	})
	func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		v, l := e.view, e.meter.live
		if len(v.Devices) != 8 || len(v.APs) != 2 || len(v.Services) != 3 || v.Services[0].Status != "up" || len(v.Bluetooth) != 1 ||
			v.Bluetooth[0].RoomID != v.Rooms[0].ID || v.Volumes[0].HostID != "pve:compute" || v.Volumes[1].HostID != "nas:files" ||
			v.Proxy.Mode != "rule" || v.Proxy.Version != "v1.20.0" || len(v.Proxy.Groups) != 3 || len(v.Proxy.Connections) != 2 {
			t.Fatal("incorrect cross-source view")
		}
		const tablet = "device:02:00:00:00:01:21"
		c := v.Proxy.Connections
		if c[0].DeviceID != tablet || c[1].DeviceID != "" || c[0].Kind != "proxy" || c[1].Kind != "direct" ||
			len(c[0].Chain) == 0 || c[0].Chain[0] != "Edge B" {
			t.Fatal("incorrect proxy flow attribution")
		}
		if len(e.meter.traffic) != 1 {
			t.Fatal("stale ledger row counted")
		}
		d := e.meter.traffic[0]
		if d.ID != tablet || d.Flows != nil || d.Upload == nil || d.Download == nil || *d.Upload <= 0 || *d.Download != 2**d.Upload ||
			*l.Upload <= 0 || *l.Upload != 2**l.LogicalUpload || *l.ProxyUpload <= 0 || *l.DirectDownload <= 0 {
			t.Fatal("misattributed or missing source deltas")
		}
		snapshot := string(encoded(t, e.snapshot(time.Now())))
		for _, marker := range []string{"private-canary", "synthetic-canary", "203.0.113.250", "demo-a", "demo-b", a.ProxySecretHex} {
			if strings.Contains(snapshot, marker) {
				t.Fatal("private source data leaked")
			}
		}
	}()
	outage.Store(true)
	wait("independent degradation", func() bool {
		want := map[string]string{"pve": "stale", "ha": "stale", "nas": "stale", "status": "stale", "version": "denied"}
		for _, s := range e.states {
			if state, ok := want[s.ID]; ok {
				if s.Status != state {
					return false
				}
			} else if s.Status != "ok" {
				return false
			}
		}
		return len(e.view.Volumes) == 0 && len(e.view.Containers) == 0 && len(e.view.Rooms) == 0 && len(e.view.APs) == 2 && len(e.view.Proxy.Connections) == 2
	})
	rejected := versionCalls.Load()
	outage.Store(false)
	wait("retry after backoff", func() bool { return healthy(true) })
	for _, paused := range []bool{true, false} {
		e.mu.Lock()
		err := e.preference(preference{Paused: &paused}, time.Now())
		e.mu.Unlock()
		must(t, err)
	}
	wait("resume after credential denial", func() bool { return healthy(true) })
	if versionCalls.Load() != rejected || rejected < 2 {
		t.Fatal("credential rejection retried or not observed")
	}
}

// Pin an ephemeral certificate only in this test process, keeping normal
// verification enabled in reader.fetch. No private key is persisted.
func sourceTestTLS(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{"nav.home.example", "metrics.home.example"},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(4 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	must(t, err)
	root := filepath.Join(t.TempDir(), "test.crt")
	must(t, os.WriteFile(root, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600))
	t.Setenv("SSL_CERT_FILE", root)
	t.Setenv("SSL_CERT_DIR", t.TempDir())
	s := httptest.NewUnstartedServer(h)
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	s.StartTLS()
	return s
}

// Each INFO soak row contains integers only. The first eight fields are
// monotonic elapsed ms, checks, in-flight readers, goroutines, allocated Go
// heap bytes, samples, total SQLite bytes and last flush age ms. The remaining
// fields are cumulative successful reads, in sourceIDs order.
func monitorSources(t *testing.T, e *engine, duration time.Duration, reads map[string]*atomic.Int64, inFlight *atomic.Int32, baseline int, proxySecret string) {
	t.Helper()
	start := time.Now()
	last := start
	checks := 0
	check := func(report, final bool) {
		e.mu.Lock()
		defer e.mu.Unlock()
		now := time.Now()
		elapsed := now.Sub(start)
		if now.Sub(last) > 4*time.Second || e.storageError || e.hist.paused || e.generation != 0 || len(e.states) != 13 {
			t.Fatal("collection discontinuity or storage error")
		}
		last = now
		checks++
		for _, st := range e.states {
			id := st.ID
			s := e.profile.Sources[id]
			x := e.entries[id]
			if st.Status != "ok" || x.Status != "ok" || x.failures != 0 || st.SampledAt <= 0 || st.ReceivedAt <= 0 ||
				now.UnixMilli() >= st.ExpiresAt || now.UnixMilli()-st.ReceivedAt > int64(s.Interval+3)*1000 {
				t.Fatal("stale or incomplete source", id)
			}
			if final {
				n := reads[id].Load()
				// A 250 ms scheduler tick and process jitter can delay each
				// poll slightly. Every source must have been refreshed.
				if n < max(int64(2), 1+int64(duration/(time.Duration(s.Interval+1)*time.Second))) ||
					n > 3+int64(elapsed/(time.Duration(s.Interval)*time.Second)) {
					t.Fatal("source cadence outside expected range", id, n)
				}
			}
		}
		v := e.view
		if len(v.Devices) != 8 || len(v.Services) != 3 || len(v.APs) != 2 || len(v.Rooms) != 3 || len(v.Bluetooth) != 1 ||
			len(v.Volumes) != 2 || len(v.Containers) != 4 || len(v.Proxy.Connections) != 2 || len(v.Proxy.Groups) != 3 ||
			v.Proxy.Connections[0].DeviceID != "device:02:00:00:00:01:21" || v.Proxy.Connections[1].DeviceID != "" {
			t.Fatal("source projection degraded")
		}
		if elapsed >= 20*time.Second {
			l := e.meter.live
			// The ledger needs a second poll before the first device mean.
			ledgerDue := elapsed >= time.Duration(e.profile.Sources["devices"].Interval+3)*time.Second
			if l.Upload == nil || l.LogicalUpload == nil || *l.Upload <= 0 || *l.Upload != 2*(*l.LogicalUpload) ||
				l.ProxyUpload == nil || *l.ProxyUpload <= 0 || l.DirectDownload == nil || *l.DirectDownload <= 0 ||
				(ledgerDue && (len(e.meter.traffic) != 1 || e.meter.traffic[0].ID != "device:02:00:00:00:01:21")) ||
				len(e.hist.hours) == 0 || now.UnixMilli()-e.hist.lastFlush > 65000 {
				t.Fatal("lost rate, ownership or history")
			}
		}
		if len(e.meter.samples) > 1200 || len(e.hist.events) > 1000 || runtime.NumGoroutine() > baseline+64 {
			t.Fatal("collector exceeded bounded state")
		}
		if !report {
			return
		}
		snapshot := string(encoded(t, e.snapshot(now)))
		for _, marker := range []string{"private-canary", "synthetic-canary", "203.0.113.250", "demo-a", "demo-b", proxySecret} {
			if strings.Contains(snapshot, marker) {
				t.Fatal("source data leaked")
			}
		}
		var integrity string
		must(t, e.hist.db.QueryRow("PRAGMA quick_check").Scan(&integrity))
		if integrity != "ok" {
			t.Fatal("history integrity check failed")
		}
		var size int64
		for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			fi, err := os.Lstat(filepath.Join(e.profile.DataDir, "history.db"+suffix))
			if os.IsNotExist(err) && suffix != "" {
				continue
			}
			must(t, err)
			if !fi.Mode().IsRegular() || fi.Mode().Perm()&0077 != 0 {
				t.Fatal("history ownership or permissions")
			}
			size += fi.Size()
		}
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		if size <= 0 || size > 8<<20 || stats.HeapAlloc > 160<<20 {
			t.Fatal("test database or heap growth")
		}
		age := int64(0)
		if e.hist.lastFlush > 0 {
			age = now.UnixMilli() - e.hist.lastFlush
		}
		line := fmt.Sprintf("INFO soak=%d,%d,%d,%d,%d,%d,%d,%d", elapsed.Milliseconds(), checks, inFlight.Load(), runtime.NumGoroutine(), stats.HeapAlloc, len(e.meter.samples), size, age)
		for _, id := range sourceIDs {
			line += "," + strconv.FormatInt(reads[id].Load(), 10)
		}
		fmt.Println(line)
	}
	check(true, false)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	nextReport := 30 * time.Second
	for {
		select {
		case <-t.Context().Done():
			t.Fatal("soak cancelled")
		case <-ticker.C:
			elapsed := time.Since(start)
			final := elapsed >= duration
			check(final || elapsed >= nextReport, final)
			if final {
				return
			}
			if elapsed >= nextReport {
				nextReport += 30 * time.Second
			}
		}
	}
}

// Called only after engine.run has joined its workers. Verify the actual
// persisted hour buckets on a fresh SQLite connection, then confirm cleanup.
func checkSourceShutdown(t *testing.T, e *engine, baseline int) {
	t.Helper()
	now := time.Now()
	must(t, e.hist.flush(now.UnixMilli()))
	must(t, e.hist.db.Close())
	reloaded, err := openHistory(e.profile.DataDir, e.profile.RetentionDays, e.hist.ready, now)
	must(t, err)
	must(t, reloaded.db.Close())
	if reloaded.paused || len(reloaded.hours) == 0 || !slices.Equal(reloaded.hours, e.hist.hours) || !slices.Equal(reloaded.events, e.hist.events) {
		t.Fatal("history changed after close and reopen")
	}
	for until := time.Now().Add(2 * time.Second); runtime.NumGoroutine() > baseline+2 && time.Now().Before(until); {
		time.Sleep(50 * time.Millisecond)
	}
	if runtime.NumGoroutine() > baseline+2 {
		t.Fatal("goroutines did not drain")
	}
	fmt.Printf("INFO soak-reopen=%d,%d,%d,%d\n", len(reloaded.hours), len(reloaded.events), baseline, runtime.NumGoroutine())
}
