package observe

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"homelab-agent/internal/auth"
	"homelab-agent/internal/projection"
)

func TestMeterWindowsAndReset(t *testing.T) {
	var m meter
	s := Source{TTL: 4, Interval: 1}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.FixedZone("Asia/Shanghai", 28800)).UnixMilli()
	a := counters{Device: "eth7", L3: "pppoe-current", Index: "7/13", Proto: "pppoe", Up: true, Physical: &pair{110, 250}, Logical: &pair{80, 130}}
	if m.network(at-1000, s, a) != nil || m.live.Upload != nil {
		t.Fatal("first sample")
	}
	b := a
	b.Physical = &pair{150, 330}
	b.Logical = &pair{98, 176}
	w := m.network(at+1000, s, b)
	if len(w) != 2 || w[0].Upload != 20 || w[1].Time != at || *m.live.Upload != 20 || *m.live.Download != 40 || *m.live.LogicalUpload != 9 {
		t.Fatalf("physical, PPP or clock: %+v", w)
	}
	if m.network(at+2000, s, a) != nil || m.live.Upload != nil {
		t.Fatal("reset")
	}
	if m.network(at+9000, s, b) != nil {
		t.Fatal("gap")
	}
	b.Index = "7/14"
	if m.network(at+10000, s, b) != nil {
		t.Fatal("new interface")
	}
	if len(m.network(at+11000, s, b)) != 1 || m.live.Upload == nil || *m.live.Upload != 0 {
		t.Fatal("measured zero")
	}
	b.Up = false
	if m.network(at+12000, s, b) != nil || m.live.Download != nil {
		t.Fatal("down")
	}
	t.Log("2s physical 20/40 B/s, logical 9/23 B/s; 20/40 bytes in each hour; new interface and resets produce a gap")
}

func TestFlowDeltaAndIdentity(t *testing.T) {
	s := Source{TTL: 5, Interval: 1}
	var m meter
	raw := []byte(`{"columns":["family","mac","ip","rx_bytes","tx_bytes"],"data":[[4,"02:00:00:00:00:af","192.0.2.5",200,140]]}`)
	l, err := parseLedger(raw)
	must(t, err)
	d := projection.Device{ID: "a", MAC: "02:00:00:00:00:AF", Addresses: []string{"192.0.2.5"}, Status: "online"}
	v := projection.View{Devices: []projection.Device{d}}
	m.devices(1000, s, l, v)
	if len(m.traffic) != 0 {
		t.Fatal("first interval")
	}
	l.Totals["02:00:00:00:00:af@192.0.2.5"] = pair{165, 299}
	l.Active = flowCounts(t.Context(), strings.NewReader("udp src=192.0.2.5 dst=198.51.100.5 src=198.51.100.5\n"))
	m.devices(2000, s, l, v)
	if len(m.traffic) != 1 || *m.traffic[0].Download != 99 || *m.traffic[0].Flows != 1 {
		t.Fatal("ledger")
	}
	v.Devices[0].MAC = "02:00:00:00:00:aa"
	l.Active = nil
	m.devices(3000, s, l, v)
	if len(m.traffic) != 0 {
		t.Fatal("identity reuse")
	}
	var p projection.Proxy
	for _, k := range []string{"direct", "proxy", "unknown", "reject"} {
		p.Connections = append(p.Connections, projection.Connection{ID: k, Kind: k, Upload: 5})
	}
	m.proxy(1000, s, p)
	for i := range p.Connections {
		p.Connections[i].Upload += uint64(i + 1)
	}
	m.proxy(2000, s, p)
	if *m.live.DirectUpload != 1 || *m.live.ProxyUpload != 2 {
		t.Fatal("inferred traffic")
	}
	p.Connections[1].Upload = 0
	m.proxy(3000, s, p)
	if m.live.ProxyUpload != nil {
		t.Fatal("restarted controller")
	}
}
func TestEventHistoryAndDiskLoss(t *testing.T) {
	e := fixture(t)
	h := e.hist
	ms := instant.UnixMilli()
	v := e.view
	v.Devices = append([]projection.Device{}, v.Devices...)
	i := 0
	for ; i < len(v.Devices) && v.Devices[i].AP == ""; i++ {
	}
	if i == len(v.Devices) {
		t.Fatal("fixture")
	}
	v.Devices[i].AP = "Lab C"
	v.Devices[i].Addresses = []string{"192.0.2.199"}
	ev := changes(ms, e.view, v, line{}, line{})
	if len(ev) != 2 || ev[0].Kind != "address" || ev[1].Kind != "ap" {
		t.Fatal(ev)
	}
	must(t, h.append(ms, ev, []window{{ms, pair{10, 22}}}))
	must(t, h.append(ms+1000, nil, []window{{ms, pair{1, 3}}}))
	must(t, e.preference(preference{Paused: new(true)}, instant.Add(time.Second)))
	must(t, h.db.Close())
	reload, err := openHistory(e.profile.DataDir, 7, func() error { return nil }, instant.Add(time.Minute))
	must(t, err)
	defer reload.db.Close()
	if !reload.paused || len(reload.events) != 2 || len(reload.hours) != 1 || reload.hours[0].Download != 25 {
		t.Fatal("readback")
	}
	e.hist = reload
	must(t, e.preference(preference{Clear: "events", Confirm: true}, instant))
	if len(e.hist.hours) == 0 || len(e.hist.events) != 0 {
		t.Fatal("destructive clear")
	}
	reload.ready = func() error { return errors.New("no space") }
	if e.preference(preference{Clear: "traffic", Confirm: true}, instant) == nil || len(reload.hours) != 1 || !e.storageError {
		t.Fatal("false success")
	}
	dir := t.TempDir()
	if _, err = openHistory(dir, 1, reload.ready, instant); err == nil {
		t.Fatal("missing volume")
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatal("wrote to fallback")
	}
}
func TestDegradation(t *testing.T) {
	e := fixture(t)
	for _, id := range []string{"ac", "nas", "ha", "pve", "connections"} {
		x := e.entries[id]
		x.accept(e.profile.Sources[id], nil, context.DeadlineExceeded, instant.Add(time.Second))
		if x.Status != "stale" || x.SampledAt == 0 || x.next <= instant.UnixMilli() {
			t.Fatal(id)
		}
	}
	e.refresh(instant.Add(2 * time.Second))
	if len(e.view.Services) == 0 || len(e.view.Devices) == 0 || len(e.view.Proxy.Connections) != 0 || e.storageError || len(e.hist.events) > 0 {
		t.Fatal("fault leaked across sources")
	}
	for _, ap := range e.view.APs {
		if len(ap.Radios) > 0 {
			t.Fatal("stale RF")
		}
	}
	e.refresh(instant.Add(10 * time.Minute))
	if len(e.view.Devices) != 0 || len(e.view.Nodes) == 0 {
		t.Fatal("stale clients or missing declarations")
	}
}

func TestWorkerBoundCancellationAndRevocation(t *testing.T) {
	p := testProfile(t)
	a, err := auth.BuildConfig("SyntheticOnly!89", nil)
	must(t, err)
	path := filepath.Join(p.DataDir, "auth.json")
	must(t, os.WriteFile(path, encoded(t, a), 0600))
	h, err := openHistory(p.DataDir, 1, func() error { return nil }, instant)
	must(t, err)
	defer h.db.Close()
	e := newEngine(p, h)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var active, total atomic.Int32
	started := make(chan struct{}, 20)
	read := func(ctx context.Context, id string, s Source) (json.RawMessage, error) {
		active.Add(1)
		defer active.Add(-1)
		total.Add(1)
		started <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	done := make(chan error, 1)
	go func() { done <- e.run(ctx, read) }()
	for range 4 {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("worker did not start")
		}
	}
	e.mu.Lock()
	err = e.preference(preference{Paused: new(true)}, time.Now())
	e.mu.Unlock()
	must(t, err)
	must(t, os.WriteFile(path, []byte("{}"), 0600))
	select {
	case err = <-done:
		if err == nil || active.Load() != 0 || total.Load() != 4 {
			t.Fatalf("revocation: %v, active %d total %d", err, active.Load(), total.Load())
		}
	case <-time.After(4 * time.Second):
		t.Fatal("workers not stopped")
	}
}

func TestBackwardsHourIsNotLost(t *testing.T) {
	e := fixture(t)
	h := e.hist
	ms := instant.UnixMilli()
	for _, w := range []window{{ms, pair{10, 11}}, {ms - 3600000, pair{8, 17}}, {ms - 3600000, pair{5, 7}}} {
		must(t, h.append(ms, nil, []window{w}))
		must(t, h.flush(ms))
	}
	must(t, h.db.Close())
	back, err := openHistory(e.profile.DataDir, 7, func() error { return nil }, instant)
	must(t, err)
	defer back.db.Close()
	if len(back.hours) != 2 || back.hours[0].Download != 24 || back.hours[1].Upload != 10 {
		t.Fatal(back.hours)
	}
}

func TestWallClockCorrection(t *testing.T) {
	e := fixture(t)
	h := e.hist
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e.pollCancel = cancel
	e.checkClock(instant)
	e.entries["ac"].accept(e.profile.Sources["ac"], nil, denied, instant)
	e.entries["wan"].active = true
	e.entries["wan"].next = instant.UnixMilli() + 1000
	e.meter.wanAt = instant.UnixMilli()
	past := instant.Add(-2 * time.Hour)
	must(t, h.append(instant.UnixMilli(), []event{{Time: instant.UnixMilli(), Kind: "wan"}}, nil))
	e.checkClock(past)
	x := e.entries["wan"]
	if ctx.Err() == nil || e.generation != 1 || x.active || x.next != 0 || x.SampledAt != 0 || e.meter.wanAt != 0 || e.entries["ac"].Status != "denied" {
		t.Fatal("old poller, counter or credential retried")
	}
	x.accept(e.profile.Sources["wan"], encoded(t, counters{Up: true, Device: "wan", Physical: &pair{22, 44}}), nil, past)
	e.refresh(past)
	if x.Status != "ok" || e.meter.live.Upload != nil {
		t.Fatal("failed to rebaseline")
	}
	must(t, h.append(past.UnixMilli(), nil, []window{{past.UnixMilli(), pair{23, 45}}}))
	if h.dirty || h.lastFlush != past.UnixMilli() {
		t.Fatal("write suspended")
	}
	must(t, h.append(past.UnixMilli(), []event{{Time: past.UnixMilli(), Kind: "ap"}}, nil))
	later := instant.Add(time.Duration(h.days)*24*time.Hour - time.Hour)
	must(t, h.append(later.UnixMilli(), nil, nil))
	must(t, h.flush(later.UnixMilli()))
	must(t, h.db.Close())
	back, err := openHistory(e.profile.DataDir, h.days, func() error { return nil }, later)
	must(t, err)
	defer back.db.Close()
	if len(back.events) != 1 || back.events[0].Time != instant.UnixMilli() {
		t.Fatal(back.events)
	}
}

// Compare like-for-like samples. Only this fixture specifies an exact common
// window. In the live profile WAN and device ledgers may have different clocks.
func TestCommonWindow(t *testing.T) {
	var m meter
	cfg := Source{TTL: 5, Interval: 2}
	d := projection.Device{ID: "sample", MAC: "02:00:00:00:00:af", Addresses: []string{"192.0.2.5"}, Status: "online"}
	v := projection.View{Devices: []projection.Device{d}}
	for i := uint64(0); i <= 1; i++ {
		at := instant.UnixMilli() + int64(i)*2000
		windows := m.network(at, cfg, counters{Device: "eth7", L3: "ppp-sample", Up: true, Physical: &pair{1000 + i*1000, 2000 + i*2000}, Logical: &pair{900 + i*920, 1800 + i*1840}})
		v.Proxy.Connections = []projection.Connection{
			{ID: "relay", Kind: "proxy", Upload: i * 300, Download: i * 600},
			{ID: "local", Kind: "direct", Upload: i * 100, Download: i * 200},
			{ID: "unclassified", Kind: "unknown", Upload: i * 20, Download: i * 40},
		}
		if i == 0 {
			v.Proxy.Connections = append(v.Proxy.Connections, projection.Connection{ID: "short", Kind: "proxy", Upload: 3000, Download: 6000})
		}
		m.proxy(at, cfg, v.Proxy)
		l := ledger{Totals: map[string]pair{d.MAC + "@" + d.Addresses[0]: {i * 760, i * 1520}},
			Active: flowCounts(t.Context(), strings.NewReader("tcp src=192.0.2.5 dst=198.51.100.3 src=198.51.100.3\n"))}
		m.reconcile(v)
		m.devices(at, cfg, l, v)
		if i == 1 && (len(windows) != 1 || windows[0].Upload != 1000 || windows[0].Download != 2000) {
			t.Fatal("WAN double counting", windows)
		}
	}
	if len(m.traffic) != 1 || *m.traffic[0].Flows != 1 || *m.live.ProxyUpload != 150 || *m.live.DirectUpload != 50 || *m.live.ProxyDownload != 300 || *m.live.DirectDownload != 100 {
		t.Fatal("flow classification")
	}
	up := *m.live.Upload - *m.traffic[0].Upload
	down := *m.live.Download - *m.traffic[0].Download
	if up != 120 || down != 240 || *m.live.LogicalUpload != 460 || *m.live.LogicalDownload != 920 {
		t.Fatal("meter disagreement", up, down)
	}
	t.Logf("2s, B/s up/down: physical 500/1000, logical 460/920, endpoint 380/760, proxy 150/300, direct 50/100, physical minus endpoint %.0f/%.0f (unattributed, not direct)", up, down)
}
