package observe

import (
	"math"
	"testing"
	"time"

	"homelab-agent/internal/projection"
)

func TestObservedBytes(t *testing.T) {
	const ip = "192.0.2.83"
	const mac = "02:00:00:00:00:83"
	v := projection.View{Devices: []projection.Device{{ID: "a", MAC: mac, Addresses: []string{ip}, Status: "online"}}}
	s := Source{Interval: 30, TTL: 45}
	base := time.Date(2026, 12, 30, 16, 0, 0, 0, time.UTC).UnixMilli()
	var m meter
	put := func(sec int64, n uint64) perDevice {
		m.devices(base+sec*1000, s, ledger{Totals: map[string]pair{mac + "@" + ip: {n, n * 2}}, Active: map[string]int{ip: 0}}, v)
		if len(m.traffic) != 1 {
			t.Fatal("missing row", sec)
		}
		return m.traffic[0]
	}
	missing := func(r perDevice) {
		t.Helper()
		if r.MeasuredMS != 0 || r.MeasuredUpload != nil || r.MeasuredDownload != nil {
			t.Fatal("invented sum")
		}
	}
	check := func(r perDevice, ms int64, window, sum uint64) {
		t.Helper()
		if r.MeasuredMS != ms || r.WindowMS != 30000 || r.UploadBytes == nil || r.DownloadBytes == nil || r.MeasuredUpload == nil || r.MeasuredDownload == nil || *r.UploadBytes != window || *r.DownloadBytes != 2*window || *r.MeasuredUpload != sum || *r.MeasuredDownload != 2*sum {
			t.Fatal("wrong window or cumulative", r)
		}
	}
	missing(put(-100, 10))
	old := put(-70, 15)
	check(put(-40, 15), 60000, 0, 5)
	check(put(-10, 20), 90000, 5, 10)
	check(old, 30000, 5, 5)
	m.reconcile(v, base)
	missing(m.traffic[0])
	crossed := put(20, 28)
	missing(crossed)
	if crossed.UploadBytes == nil || *crossed.UploadBytes != 8 {
		t.Fatal("crossing lost measured window")
	}
	check(put(50, 35), 30000, 7, 7)
	missing(put(80, 2))
	check(put(110, 5), 30000, 3, 3)
	missing(put(156, 30))
	check(put(186, 33), 30000, 3, 3)
	v.Devices[0].Conflict = true
	m.reconcile(v, base+187000)
	v.Devices[0].Conflict = false
	missing(put(216, 88))
	check(put(246, 89), 30000, 1, 1)
	var b perDevice
	b.recordWindow(pair{math.MaxUint64, 1}, 1000, base+1000, perDevice{})
	var c perDevice
	c.recordWindow(pair{1, 4}, 1000, base+2000, b)
	missing(c)
	if c.UploadBytes == nil || *c.UploadBytes != 1 {
		t.Fatal("valid window lost")
	}
}

func TestProxyOverflow(t *testing.T) {
	var m meter
	v := projection.Proxy{Connections: []projection.Connection{{ID: "1", Kind: "proxy"}, {ID: "2", Kind: "proxy"}, {ID: "3", Kind: "proxy"}, {ID: "4", Kind: "direct"}}}
	s := Source{Interval: 2, TTL: 8}
	m.proxy(1000, s, v)
	v.Connections[0].Upload = math.MaxUint64
	v.Connections[1].Upload = 1
	v.Connections[3].Download = 2
	m.proxy(3000, s, v)
	if m.live.ProxyUpload != nil || m.live.ProxyDownload != nil || m.live.DirectDownload == nil || *m.live.DirectDownload != 1 {
		t.Fatal("overflow or unrelated direct sample lost")
	}
}

func TestSourceDiagnostics(t *testing.T) {
	src := Source{Interval: 3, TTL: 150, localView: true}
	e := newEngine(&Profile{Sources: map[string]Source{"wan": {}, "ha": src, "version": {}, "ips": {}}}, &history{})
	for id, want := range map[string]string{"wan": "local", "ha": "signed", "version": "controller", "ips": "https", "nav": ""} {
		if e.entries[id].Mode != want {
			t.Fatal(id)
		}
	}
	now := time.Unix(1800000000, 0)
	x := e.entries["ha"]
	for err, want := range map[error]string{errNoPublication: "missing", invalid: "invalid", projection.ErrStale: "expired", projection.ErrAuth: "credential"} {
		x.accept(src, nil, err, now)
		if x.Reason != want || x.raw != nil {
			t.Fatal(want)
		}
	}
	e.hist.paused = true
	e.meter.traffic = []perDevice{{ID: "a", MeasuredMS: 50}}
	e.reset()
	if len(e.meter.traffic) != 0 {
		t.Fatal("session did not reset")
	}
}
