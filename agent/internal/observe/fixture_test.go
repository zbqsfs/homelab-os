package observe

import (
	"encoding/json"
	"homelab-agent/internal/auth"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var instant = time.Unix(1767225600, 0)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func testProfile(t *testing.T) *Profile {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"site", "observe"} {
		b, e := os.ReadFile("../../../deploy/observe/" + name + ".example.json")
		must(t, e)
		must(t, os.WriteFile(filepath.Join(dir, name+".json"), b, 0600))
	}
	p, e := Load(dir)
	must(t, e)
	return p
}
func encoded(t *testing.T, v any) []byte { t.Helper(); b, e := json.Marshal(v); must(t, e); return b }
func fixture(t *testing.T) *engine {
	p := testProfile(t)
	h, err := openHistory(p.DataDir, p.RetentionDays, func() error { return nil }, instant)
	must(t, err)
	t.Cleanup(func() { h.db.Close() })
	e := newEngine(p, h)
	raw, err := os.ReadFile("../projection/testdata/inputs.json")
	must(t, err)
	var in map[string]json.RawMessage
	must(t, json.Unmarshal(raw, &in))
	for k, b := range in {
		if _, known := e.entries[k]; !known {
			continue
		}
		e.entries[k].accept(p.Sources[k], b, nil, instant)
		if e.entries[k].Status != "ok" {
			t.Fatal(k, e.entries[k].Status)
		}
	}
	e.refresh(instant)
	return e
}
func demo(t *testing.T) *engine {
	e := fixture(t)
	gen := rand.New(rand.NewPCG(17, 42))
	h := e.hist
	for i := 24; i >= 1; i-- {
		if i == 18 {
			continue
		}
		h.hours = append(h.hours, window{instant.Add(-time.Duration(i) * time.Hour).UnixMilli(), pair{uint64(gen.IntN(1 << 29)), uint64(gen.IntN(1 << 31))}})
	}
	var count pair
	inputs := e.inputs()
	e.reset()
	for i := 0; i < 320; i++ {
		at := instant.Add(time.Duration(i-319) * time.Second)
		count.Upload += uint64(gen.IntN(800000) + 100000)
		count.Download += uint64(gen.IntN(2000000) + 2000000*(1+(i/62)%3))
		n := counters{Up: true, Device: "eth7", L3: "pppoe-wan", Proto: "pppoe", Speed: 1000, Index: "1/2", Physical: &count, Logical: &count, Latency: new(11.4)}
		if i == 310 {
			n.Up = false
		}
		e.entries["wan"].accept(e.profile.Sources["wan"], encoded(t, n), nil, at)
		e.entries["devices"].accept(e.profile.Sources["devices"], encoded(t, ledger{Totals: map[string]pair{"02:00:00:00:01:21@192.0.2.121": {count.Upload / 3, count.Download / 2}, "02:00:00:00:01:22@192.0.2.122": {count.Upload / 2, count.Download / 4}}}), nil, at)
		raw := map[string]any{"connections": []any{
			map[string]any{"id": "proxy-1", "start": "2025-12-31T23:56:00Z", "chains": []string{"Edge B", "Main"}, "upload": count.Upload / 2, "download": count.Download / 3, "metadata": map[string]string{"sourceIP": "192.0.2.121", "network": "tcp"}},
			map[string]any{"id": "direct-1", "chains": []string{"DIRECT"}, "upload": count.Upload / 5, "download": count.Download / 4, "metadata": map[string]string{"sourceIP": "192.0.2.122", "network": "udp"}},
		}}
		e.entries["connections"].accept(e.profile.Sources["connections"], encoded(t, raw), nil, at)
		if i == 316 {
			for _, id := range sourceIDs {
				if id != "wan" && id != "devices" && id != "connections" {
					x := e.entries[id]
					x.accept(e.profile.Sources[id], inputs[id], nil, instant)
				}
			}
		}
		e.refresh(at)
	}
	return e
}
func TestHouseholdSnapshot(t *testing.T) {
	e := demo(t)
	if e.storageError || e.meter.live.Download == nil || len(e.view.Devices) < 2 || len(e.hist.events) < 2 {
		t.Fatalf("unexpected snapshot, history=%v", e.hist.events)
	}
	if dst := os.Getenv("HL_TEST_OUTPUT"); dst != "" {
		must(t, os.WriteFile(filepath.Join(dst, "sample.json"), encoded(t, e.snapshot(instant)), 0600))
	}
}

// Explicit local integration harness. Compiled only by go test, no network
// clients, no host probes. The reverse proxy supplies the usual headers.
func TestBrowserFixture(t *testing.T) {
	dir := os.Getenv("HL_TEST_BROWSER")
	if dir == "" {
		t.Skip("run scripts/observe-browser-test.py separately")
	}
	e := demo(t)
	a, err := auth.BuildConfig("SyntheticOnly!89", nil)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(e.profile.DataDir, "auth.json"), encoded(t, a), 0600))
	must(t, os.WriteFile(filepath.Join(dir, "header.conf"), []byte("proxy_set_header X-HL-Proxy "+a.ProxySecretHex+";\n"), 0600))
	e.profile.Site.AllowedHosts = []string{"localhost:17443"}
	e.profile.Clients = []string{"127.0.0.1"}
	static, err := staticRoot("../../../dist")
	must(t, err)
	defer static.Close()
	s := handler(e, static.FS())
	s.now = func() time.Time { return instant }
	srv := http.Server{Addr: "127.0.0.1:17418", Handler: s, ReadHeaderTimeout: time.Second * 5}
	t.Logf("fixture db=%s", e.profile.DataDir)
	must(t, srv.ListenAndServe())
}
