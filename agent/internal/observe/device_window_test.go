package observe

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"homelab-agent/internal/projection"
)

func TestDeviceWindowCadence(t *testing.T) {
	const ip = "192.0.2.51"
	const mac = "02:00:00:00:00:51"
	v := projection.View{Devices: []projection.Device{{ID: "lab", MAC: mac, Addresses: []string{ip}, Status: "online"}}}
	cfg := Source{Interval: 30, TTL: 45, Timeout: 3}
	var m meter
	step := func(at int64, up uint64, window int64, want float64) {
		t.Helper()
		m.devices(at, cfg, ledger{Totals: map[string]pair{mac + "@" + ip: {up, 2 * up}}}, v)
		if window == 0 {
			if len(m.traffic) != 0 {
				t.Fatalf("expected baseline at %d", at)
			}
			return
		}
		if len(m.traffic) != 1 {
			t.Fatalf("missing device at %d", at)
		}
		r := m.traffic[0]
		if r.WindowMS != window || r.Upload == nil || r.Download == nil || *r.Upload != want || *r.Download != 2*want {
			t.Fatalf("invalid mean at %d", at)
		}
	}
	step(1000, 0, 0, 0)
	step(31000, 3000, 30000, 100)
	step(61700, 6070, 30700, 100)
	step(91700, 6070, 30000, 0)
	step(121700, 1, 0, 0)
	step(166700, 1000, 0, 0)
	step(196700, 4000, 30000, 100)
	step(196700, 5000, 0, 0)
	step(180000, 6000, 0, 0)
	step(226000, 7000, 0, 0)
}

func TestDeviceWindowAddresses(t *testing.T) {
	const a, b = "192.0.2.51", "192.0.2.52"
	const mac = "02:00:00:00:00:51"
	const ka, kb = mac + "@" + a, mac + "@" + b
	d := projection.Device{ID: "lab", MAC: mac, Addresses: []string{a, b}, Status: "online"}
	cfg := Source{Interval: 30, TTL: 45, Timeout: 3}
	var m meter
	var at int64
	step := func(totals map[string]pair, want float64) {
		t.Helper()
		at += 30000
		m.devices(at, cfg, ledger{Totals: totals, Active: map[string]int{a: 3, b: 7}}, projection.View{Devices: []projection.Device{d}})
		if len(m.traffic) != 1 {
			t.Fatal("missing diagnostics", at)
		}
		r := m.traffic[0]
		if r.Flows == nil || *r.Flows < 3 {
			t.Fatal("lost diagnostics", at)
		}
		if want < 0 {
			if r.Upload != nil || r.Download != nil || r.WindowMS != 0 {
				t.Fatal("partial or invalid sum", at)
			}
		} else if r.WindowMS != 30000 || r.Upload == nil || *r.Upload != want || r.Download == nil || *r.Download != 0 {
			t.Fatal("wrong device sum", at)
		}
	}
	step(map[string]pair{ka: {}, kb: {}}, -1)
	d.Addresses = []string{b, a, a}
	step(map[string]pair{ka: {Upload: 3000}, kb: {Upload: 6000}}, 300)
	if *m.traffic[0].Flows != 10 {
		t.Fatal("double counted address")
	}
	step(map[string]pair{ka: {Upload: 6000}, kb: {}}, -1)
	step(map[string]pair{ka: {Upload: 9000}}, -1)
	step(map[string]pair{ka: {Upload: 12000}, kb: {}}, -1)
	step(map[string]pair{ka: {Upload: 15000}, kb: {Upload: 3000}}, 200)
	step(map[string]pair{ka: {}, kb: {}}, -1)
	step(map[string]pair{ka: {Upload: math.MaxUint64}, kb: {Upload: 1}}, -1)
	d.Conflict = true
	m.devices(at+30000, cfg, ledger{Totals: map[string]pair{ka: {}}}, projection.View{Devices: []projection.Device{d}})
	if len(m.traffic) != 0 || len(m.byAddress) != 0 {
		t.Fatal("identity conflict retained")
	}
}

func TestDeviceWindowExpiry(t *testing.T) {
	const ip = "192.0.2.51"
	const mac = "02:00:00:00:00:51"
	v := projection.View{Devices: []projection.Device{{ID: "lab", MAC: mac, Addresses: []string{ip}, Status: "online"}}}
	cfg := Source{Interval: 30, TTL: 45, Timeout: 3}
	e := &entry{sourceState: sourceState{ID: "devices"}}
	sources := map[string]Source{"devices": cfg}
	entries := map[string]*entry{"devices": e}
	var m meter
	put := func(at int64) {
		e.Status = "ok"
		e.ReceivedAt = at
		e.ExpiresAt = at + 45000
		e.raw = encoded(t, ledger{Totals: map[string]pair{mac + "@" + ip: {Upload: uint64(at)}}})
		m.update(at, entries, sources, v)
	}
	put(1000)
	put(31000)
	m.update(75999, entries, sources, v)
	if len(m.traffic) != 1 || m.traffic[0].WindowMS != 30000 {
		t.Fatal("valid mean dropped")
	}
	m.update(76000, entries, sources, v)
	if len(m.traffic) != 0 || len(m.byAddress) != 0 || len(m.bindings) != 0 {
		t.Fatal("expired state retained")
	}
	put(77000)
	if len(m.traffic) != 0 {
		t.Fatal("expired sample reused")
	}
	put(107000)
	if len(m.traffic) != 1 {
		t.Fatal("did not recover after new baseline")
	}
	v.Devices[0].Status = "unknown"
	m.update(108000, entries, sources, v)
	if len(m.traffic) != 0 || len(m.byAddress) != 0 {
		t.Fatal("unreachable address retained")
	}
}

// New lease evidence is allowed to revoke a visible average before the next poll.
func TestDeviceWindowRenewal(t *testing.T) {
	const mac = "02:00:00:00:00:51"
	const key = mac + "@192.0.2.51"
	const start int64 = 1767225600000
	v, err := projection.Build(map[string]json.RawMessage{"ips": json.RawMessage(`{"updated":1767225600,"rows":[{"ip":"192.0.2.51","devices":[{"mac":"02:00:00:00:00:51","state":"REACHABLE","expires":1767229200}]}]}`)}, time.UnixMilli(start))
	if err != nil || len(v.Devices) != 1 || len(v.Devices[0].AddressHistory) != 1 {
		t.Fatal("projection", err)
	}
	cfg := Source{Interval: 30, TTL: 45, Timeout: 3}
	var m meter
	step := func(at int64) {
		m.devices(start+at, cfg, ledger{Totals: map[string]pair{key: {Upload: uint64(at)}}}, v)
	}
	step(0)
	step(30000)
	if len(m.traffic) != 1 {
		t.Fatal("expected first window")
	}
	v.Devices[0].AddressHistory[0].Since = start + 10000
	m.reconcile(v, start+32000)
	if len(m.traffic) != 0 {
		t.Fatal("prior interval crosses confirmed lease start")
	}
	step(60000)
	if len(m.traffic) != 1 {
		t.Fatal("valid interval after renewal dropped")
	}
	v.Devices[0].AddressHistory[0].Since = start + 64000
	step(90000)
	if len(m.traffic) != 0 {
		t.Fatal("new lease reused old counters")
	}
	step(120000)
	if len(m.traffic) != 1 {
		t.Fatal("did not establish new baseline")
	}
	v.Devices[0].AddressHistory[0].LeaseUntil = start + 130000
	m.reconcile(v, start+130000)
	if len(m.traffic) != 0 || len(m.byAddress) != 0 {
		t.Fatal("expired lease kept counters")
	}
}
