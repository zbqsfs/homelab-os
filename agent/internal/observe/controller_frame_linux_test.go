package observe

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCollectorMihomo(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(nil)
	must(t, err)
	machine := strings.Repeat("a", 64)
	cfg := encoded(t, collectorConfig{1, machine, false, map[string]string{"mihomo": hex.EncodeToString(pub)}})
	for _, id := range controllerParts {
		if _, err := parseCollector(cfg, machine, map[string]Source{id: {}}); err == nil {
			t.Fatal("direct conflict", id)
		}
	}
	sources := map[string]Source{}
	keys, err := parseCollector(cfg, machine, sources)
	must(t, err)
	if len(keys) != 1 || len(sources) != 4 {
		t.Fatal("scope")
	}
	for _, id := range controllerParts {
		if s := sources[id]; !s.localView || s.TTL != 8 || s.Interval != 2 || s.Timeout != 2 {
			t.Fatal("cadence", id)
		}
	}
	body := []byte(`{"updated":1800000000000,"version":{"version":"lab"},"configs":{"mode":"rule"},"proxies":{"proxies":{}},"connections":{"connections":[]}}`)
	sig := ed25519.Sign(key, append([]byte("homelab-projection-v1\x00mihomo\x00"), body...))
	file := append(sig, body...)
	now := time.UnixMilli(1800000000000)
	for _, offset := range []int{-1, 0, 7999, 8000} {
		_, err := checkPublication("mihomo", keys["mihomo"], file, now.Add(time.Duration(offset)*time.Millisecond))
		if (err == nil) != (offset >= 0 && offset < 8000) {
			t.Fatal("timestamp", offset)
		}
	}
	if _, err := checkPublication("ha", pub, file, now); err == nil {
		t.Fatal("scope")
	}
	e := newEngine(&Profile{Sources: sources}, &history{})
	out := make(chan result, 4)
	var wg sync.WaitGroup
	e.schedule(context.Background(), now, func(ctx context.Context, id string, src Source) (json.RawMessage, error) {
		return checkPublication("mihomo", pub, file, now)
	}, out, &wg)
	wg.Wait()
	if len(out) != 1 {
		t.Fatal("uncoordinated readers")
	}
	r := <-out
	if r.id != "version" || r.err != nil {
		t.Fatal("reader")
	}
	r.now = now
	e.acceptResult(r)
	check := func(fresh bool) {
		t.Helper()
		for _, id := range controllerParts {
			x := e.entries[id]
			if x.active || (x.Status == "ok") != fresh || (x.raw != nil) != fresh || x.ExpiresAt != now.UnixMilli()+8000 {
				t.Fatal("partial or extended frame", id)
			}
		}
	}
	check(true)
	e.meter.update(now.UnixMilli(), e.entries, sources, e.view)
	r.now = now.Add(2 * time.Second)
	e.acceptResult(r)
	check(true)
	e.meter.update(r.now.UnixMilli(), e.entries, sources, e.view)
	if e.meter.proxyAt != now.UnixMilli() || len(e.meter.samples) != 1 {
		t.Fatal("reread counted as zero speed")
	}
	r.raw = []byte(strings.Replace(string(body), "rule", "direct", 1))
	e.acceptResult(r)
	check(false)
	r.raw = body
	e.acceptResult(r)
	check(false)
	r.raw = []byte(strings.Replace(string(body), "1800000000000", "1800000001000", 1))
	e.acceptResult(r)
	if len(e.inputs()) != 4 {
		t.Fatal("fresh recovery")
	}
	r.err = invalid
	e.acceptResult(r)
	if len(e.inputs()) != 0 {
		t.Fatal("withdrawal")
	}
}
func TestCollectorAtomicFailure(t *testing.T) {
	now := time.UnixMilli(1800000000000)
	base := `{"updated":1800000000000,"version":{"version":"trial"},"configs":{"mode":"rule"},"proxies":{"proxies":{}},"connections":{"connections":[]}}`
	for _, tc := range [][2]string{
		{"rule", "unknown"}, {"1800000000000", "1800000000001"}, {"1800000000000", "1799999992000"},
		{"1800000000000", "1800000000"}, {`"configs":`, `"configs":{},"configs":`},
		{`"updated":`, `"updated":1800000000000,"updated":`}, {`"configs":`, `"other":1,"configs":`},
		{`"connections":[]`, `"connections":[{}]`}, {`"proxies":{}`, `"proxies":null`},
		{`"version":{"version":"trial"},`, ""}, {`"version":{"version":"trial"}`, `"version":null`},
		{`"configs"`, `"Configs"`}, {`[]}}`, `[]}}{}`},
	} {
		raw := strings.Replace(base, tc[0], tc[1], 1)
		if raw == base {
			t.Fatal("fixture")
		}
		p := &Profile{Sources: map[string]Source{}}
		for _, id := range controllerParts {
			p.Sources[id] = Source{localView: true, Interval: 2, TTL: 8, Timeout: 2}
		}
		e := newEngine(p, &history{})
		e.acceptResult(result{id: "version", now: now, raw: []byte(raw)})
		if len(e.inputs()) != 0 {
			t.Fatal(fmt.Sprintf("invalid controller frame %q", tc))
		}
	}
}
