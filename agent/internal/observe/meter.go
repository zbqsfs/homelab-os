package observe

import (
	"encoding/json"
	"homelab-agent/internal/projection"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

type rates struct {
	Upload   *float64 `json:"upload,omitempty"`
	Download *float64 `json:"download,omitempty"`
}
type point struct {
	Time int64 `json:"time"`
	rates
	ProxyUpload   *float64 `json:"proxyUpload,omitempty"`
	ProxyDownload *float64 `json:"proxyDownload,omitempty"`
}
type line struct {
	point
	Up              *bool    `json:"up,omitempty"`
	Device          string   `json:"device,omitempty"`
	L3              string   `json:"l3,omitempty"`
	Proto           string   `json:"proto,omitempty"`
	Latency         *float64 `json:"latencyMs,omitempty"`
	Speed           int      `json:"speedMbps,omitempty"`
	LogicalUpload   *float64 `json:"logicalUpload,omitempty"`
	LogicalDownload *float64 `json:"logicalDownload,omitempty"`
	DirectUpload    *float64 `json:"directUpload,omitempty"`
	DirectDownload  *float64 `json:"directDownload,omitempty"`
}
type perDevice struct {
	ID string `json:"id"`
	rates
	Flows *int `json:"flows,omitempty"`
}
type window struct {
	Time int64 `json:"time"`
	pair
}
type event struct {
	Time   int64  `json:"time"`
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
}
type meter struct {
	prev                      counters
	wanAt, proxyAt, devicesAt int64
	byFlow                    map[string]pair
	byAddress                 map[string]pair
	bindings                  map[string]string
	live                      line
	traffic                   []perDevice
	samples                   []point
}

func gap(start, end int64, s Source) bool {
	return start == 0 || end <= start || end-start > int64(min(s.TTL, 2*s.Interval+1))*1000
}
func delta(a, b *pair) *pair {
	if a == nil || b == nil || b.Upload < a.Upload || b.Download < a.Download {
		return nil
	}
	return &pair{b.Upload - a.Upload, b.Download - a.Download}
}
func rate(d *pair, ms int64) rates {
	if d == nil || ms <= 0 {
		return rates{}
	}
	u, v := float64(d.Upload)*1000/float64(ms), float64(d.Download)*1000/float64(ms)
	return rates{&u, &v}
}
func splitWindows(start, end int64, p pair) []window {
	var out []window
	for start < end {
		hour := time.UnixMilli(start).Truncate(time.Hour).UnixMilli()
		to := min(end, hour+3600000)
		cut := func(n uint64) uint64 {
			if to == end {
				return n
			}
			return uint64(math.Floor(float64(n) * float64(to-start) / float64(end-start)))
		}
		u, d := cut(p.Upload), cut(p.Download)
		out = append(out, window{hour, pair{u, d}})
		p.Upload -= u
		p.Download -= d
		start = to
	}
	return out
}
func (m *meter) network(at int64, s Source, next counters) []window {
	old, start := m.prev, m.wanAt
	m.prev = next
	m.wanAt = at
	l := &m.live
	l.Device, l.L3, l.Proto, l.Speed, l.Up, l.Latency = next.Device, next.L3, next.Proto, next.Speed, &next.Up, next.Latency
	l.rates = rates{}
	l.LogicalUpload = nil
	l.LogicalDownload = nil
	if gap(start, at, s) || !old.Up || !next.Up || old.Index != next.Index || old.Device != next.Device || old.L3 != next.L3 || old.Proto != next.Proto || old.Uptime > next.Uptime {
		return nil
	}
	physical, logical := delta(old.Physical, next.Physical), delta(old.Logical, next.Logical)
	lr := rate(logical, at-start)
	l.LogicalUpload, l.LogicalDownload = lr.Upload, lr.Download
	// Prefer the physical port. Never substitute a reset counter with L3 bytes.
	if next.Device == "" && old.Device == "" {
		physical = logical
	}
	if physical == nil {
		return nil
	}
	l.rates = rate(physical, at-start)
	return splitWindows(start, at, *physical)
}

func (m *meter) proxy(at int64, s Source, v projection.Proxy) {
	var p, d *pair
	cur := map[string]pair{}
	for _, c := range v.Connections {
		key := c.ID + "|" + c.Kind
		n := pair{c.Upload, c.Download}
		cur[key] = n
		prev, ok := m.byFlow[key]
		if !ok || gap(m.proxyAt, at, s) {
			continue
		}
		diff := delta(&prev, &n)
		if diff == nil {
			continue
		}
		acc := &p
		switch c.Kind {
		case "direct":
			acc = &d
		case "proxy":
		default:
			continue
		}
		if *acc == nil {
			*acc = &pair{}
		}
		(*acc).Upload += diff.Upload
		(*acc).Download += diff.Download
	}
	pr, dr := rate(p, at-m.proxyAt), rate(d, at-m.proxyAt)
	m.live.ProxyUpload, m.live.ProxyDownload = pr.Upload, pr.Download
	m.live.DirectUpload, m.live.DirectDownload = dr.Upload, dr.Download
	m.proxyAt = at
	m.byFlow = cur
}

// Drop an old reading immediately when identity or reachability changes,
// even if the address ledger updates less often than the wireless source.
func (m *meter) reconcile(v projection.View) {
	bound := map[string]string{}
	for _, d := range v.Devices {
		if d.Status != "online" || d.Conflict || d.MAC == "" || len(d.Addresses) == 0 {
			continue
		}
		ips := slices.Clone(d.Addresses)
		slices.Sort(ips)
		bound[d.ID] = strings.ToLower(d.MAC) + "@" + strings.Join(ips, ",")
	}
	m.traffic = slices.DeleteFunc(m.traffic, func(row perDevice) bool {
		return bound[row.ID] == "" || bound[row.ID] != m.bindings[row.ID]
	})
	keep := map[string]bool{}
	for _, d := range v.Devices {
		if bound[d.ID] == "" || bound[d.ID] != m.bindings[d.ID] {
			continue
		}
		for _, ip := range d.Addresses {
			keep[strings.ToLower(d.MAC)+"@"+ip] = true
		}
	}
	for k := range m.byAddress {
		if !keep[k] {
			delete(m.byAddress, k)
		}
	}
	m.bindings = bound
}

func (m *meter) devices(at int64, s Source, l ledger, v projection.View) {
	m.traffic = []perDevice{}
	current := map[string]pair{}
	for _, d := range v.Devices {
		if d.Conflict || d.Status != "online" || d.MAC == "" {
			continue
		}
		var total *pair
		var flows *int
		for _, ip := range d.Addresses {
			k := strings.ToLower(d.MAC) + "@" + ip
			next, ok := l.Totals[k]
			if !ok {
				continue
			}
			if n, ok := l.Active[ip]; ok {
				if flows == nil {
					flows = new(int)
				}
				*flows += n
			}
			current[k] = next
			prev, ok := m.byAddress[k]
			if !ok || gap(m.devicesAt, at, s) {
				continue
			}
			if diff := delta(&prev, &next); diff != nil {
				if total == nil {
					total = &pair{}
				}
				total.Upload += diff.Upload
				total.Download += diff.Download
			}
		}
		if total != nil || flows != nil {
			m.traffic = append(m.traffic, perDevice{d.ID, rate(total, at-m.devicesAt), flows})
		}
	}
	m.byAddress = current
	m.devicesAt = at
}

func (m *meter) update(t int64, entries map[string]*entry, sources map[string]Source, v projection.View) []window {
	var hours []window
	current := func(id string) *entry {
		if e := entries[id]; e != nil && e.Status == "ok" && t < e.ExpiresAt {
			return e
		}
		return nil
	}
	wanSample, proxySample := false, false
	if e := current("wan"); e != nil {
		if m.wanAt != e.ReceivedAt {
			var c counters
			if json.Unmarshal(e.raw, &c) == nil {
				hours = m.network(e.ReceivedAt, sources["wan"], c)
				wanSample = true
			}
		}
	} else if m.wanAt != 0 {
		m.live = line{point: point{ProxyUpload: m.live.ProxyUpload, ProxyDownload: m.live.ProxyDownload}, DirectUpload: m.live.DirectUpload, DirectDownload: m.live.DirectDownload}
		m.wanAt = 0
		wanSample = true
	}
	m.reconcile(v)
	if e := current("devices"); e != nil {
		if m.devicesAt != e.ReceivedAt {
			var l ledger
			if json.Unmarshal(e.raw, &l) == nil {
				m.devices(e.ReceivedAt, sources["devices"], l, v)
			}
		}
	} else {
		m.devicesAt = 0
		m.traffic = []perDevice{}
	}
	if e := current("connections"); e != nil {
		if m.proxyAt != e.ReceivedAt {
			m.proxy(e.ReceivedAt, sources["connections"], v.Proxy)
			proxySample = true
		}
	} else if m.proxyAt != 0 {
		m.proxyAt = 0
		m.live.ProxyUpload = nil
		m.live.ProxyDownload = nil
		m.live.DirectUpload = nil
		m.live.DirectDownload = nil
		proxySample = true
	}
	if wanSample || proxySample {
		m.live.Time = t
		p := m.live.point
		// Independent clocks: missing intervals must not repeat an old bar.
		if !wanSample {
			p.rates = rates{}
		}
		if !proxySample {
			p.ProxyUpload = nil
			p.ProxyDownload = nil
		}
		if len(m.samples) > 0 && m.samples[len(m.samples)-1].Time/1000 == t/1000 {
			prev := m.samples[len(m.samples)-1]
			if !wanSample {
				p.rates = prev.rates
			}
			if !proxySample {
				p.ProxyUpload, p.ProxyDownload = prev.ProxyUpload, prev.ProxyDownload
			}
			m.samples[len(m.samples)-1] = p
		} else {
			if len(m.samples) > 0 {
				last := m.samples[len(m.samples)-1].Time
				if t-last > int64(max(1, sources["wan"].Interval))*2000 {
					m.samples = append(m.samples, point{Time: last + 1000})
				}
			}
			m.samples = append(m.samples, p)
		}
		if len(m.samples) > 1200 {
			m.samples = m.samples[len(m.samples)-1200:]
		}
	}
	return hours
}

func changes(t int64, a, b projection.View, old, newLine line) []event {
	var out []event
	add := func(id, k, before, after string) {
		if before != "" && after != "" && before != after {
			out = append(out, event{t, id, k, before, after})
		}
	}
	if old.Up != nil && newLine.Up != nil {
		state := func(l line) string {
			if !*l.Up {
				return "down"
			}
			return "up " + l.Device + " " + l.L3
		}
		add("wan", "wan", state(old), state(newLine))
	}
	byID := map[string]projection.Device{}
	for _, d := range a.Devices {
		byID[d.ID] = d
	}
	ips := func(d projection.Device) string {
		x := slices.Clone(d.Addresses)
		slices.Sort(x)
		return strings.Join(x, ", ")
	}
	for _, d := range b.Devices {
		old, ok := byID[d.ID]
		if !ok || old.Conflict || d.Conflict || d.MAC == "" || d.Status != "online" || old.Status != "online" {
			continue
		}
		add(d.ID, "address", ips(old), ips(d))
		add(d.ID, "ap", old.AP, d.AP)
		if old.RSSI != nil && d.RSSI != nil && (*old.RSSI < -70) != (*d.RSSI < -70) {
			add(d.ID, "signal", strconv.Itoa(*old.RSSI), strconv.Itoa(*d.RSSI))
		}
	}
	services := map[string]string{}
	for _, svc := range a.Services {
		services[svc.ID] = svc.Status
	}
	for _, svc := range b.Services {
		if svc.Status != "unknown" && services[svc.ID] != "unknown" {
			add(svc.ID, "service", services[svc.ID], svc.Status)
		}
	}
	return out
}
