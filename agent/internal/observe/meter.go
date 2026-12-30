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
	Flows            *int    `json:"flows,omitempty"`
	WindowMS         int64   `json:"windowMs,omitempty"`
	UploadBytes      *uint64 `json:"uploadBytes,omitempty"`
	DownloadBytes    *uint64 `json:"downloadBytes,omitempty"`
	MeasuredUpload   *uint64 `json:"measuredUpload,omitempty"`
	MeasuredDownload *uint64 `json:"measuredDownload,omitempty"`
	MeasuredMS       int64   `json:"measuredMs,omitempty"`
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
	var badProxy, badDirect bool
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
		acc, overflow := &p, &badProxy
		switch c.Kind {
		case "direct":
			acc, overflow = &d, &badDirect
		case "proxy":
		default:
			continue
		}
		if *acc == nil {
			*acc = &pair{}
		}
		if *overflow || diff.Upload > math.MaxUint64-(*acc).Upload || diff.Download > math.MaxUint64-(*acc).Download {
			*overflow = true
			*acc = nil
			continue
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

// Day boundary for the household. The counters are session-local and include
// only consecutive, fully observed windows on the same address binding.
func householdDay(ms int64) int64 { return time.UnixMilli(ms).UTC().Add(8*time.Hour).Unix() / 86400 }

func (row *perDevice) recordWindow(total pair, elapsed, at int64, prev perDevice) {
	row.rates = rate(&total, elapsed)
	row.WindowMS = elapsed
	row.UploadBytes, row.DownloadBytes = &total.Upload, &total.Download
	if householdDay(at-elapsed) != householdDay(at) {
		return
	}
	sum := total
	if prev.MeasuredMS > 0 {
		if *prev.MeasuredUpload > math.MaxUint64-total.Upload || *prev.MeasuredDownload > math.MaxUint64-total.Download {
			return
		}
		sum.Upload += *prev.MeasuredUpload
		sum.Download += *prev.MeasuredDownload
	}
	row.MeasuredUpload, row.MeasuredDownload = &sum.Upload, &sum.Download
	row.MeasuredMS = prev.MeasuredMS + elapsed
}

// Drop an old reading immediately when identity or reachability changes,
// even if the address ledger updates less often than the wireless source.
func (m *meter) reconcile(v projection.View, at int64) map[string][]string {
	bound := map[string]string{}
	eligible := map[string][]string{}
	since := map[string]int64{}
	keep := map[string]bool{}
	for _, d := range v.Devices {
		ips := d.MeterAddresses(at)
		if len(ips) == 0 {
			continue
		}
		slices.Sort(ips)
		ips = slices.Compact(ips)
		eligible[d.ID] = ips
		// New lease evidence can invalidate a cached window even when
		// the MAC and IP did not change between publications.
		for _, a := range d.AddressHistory {
			if !a.Historical && a.Since > since[d.ID] {
				if _, found := slices.BinarySearch(ips, a.IP); found {
					since[d.ID] = a.Since
				}
			}
		}
		prefix := strings.ToLower(d.MAC) + "@"
		bound[d.ID] = prefix + strings.Join(ips, ",")
		if bound[d.ID] == m.bindings[d.ID] && since[d.ID] <= m.devicesAt {
			for _, ip := range ips {
				keep[prefix+ip] = true
			}
		}
	}
	m.traffic = slices.DeleteFunc(m.traffic, func(row perDevice) bool {
		return bound[row.ID] == "" || bound[row.ID] != m.bindings[row.ID] || since[row.ID] > m.devicesAt-row.WindowMS
	})
	for i := range m.traffic {
		row := &m.traffic[i]
		if householdDay(at) != householdDay(m.devicesAt) || since[row.ID] > m.devicesAt-row.MeasuredMS {
			row.MeasuredMS = 0
			row.MeasuredUpload, row.MeasuredDownload = nil, nil
		}
	}
	for k := range m.byAddress {
		if !keep[k] {
			delete(m.byAddress, k)
		}
	}
	m.bindings = bound
	return eligible
}

func (m *meter) devices(at int64, s Source, l ledger, v projection.View) {
	eligible := m.reconcile(v, at)
	previous := make(map[string]perDevice, len(m.traffic))
	for _, row := range m.traffic {
		previous[row.ID] = row
	}
	m.traffic = []perDevice{}
	current := map[string]pair{}
	elapsed := at - m.devicesAt
	// The reader reports cumulative counters. Only two complete, unexpired
	// samples can establish a mean. Never assume the configured interval.
	fresh := !gap(m.devicesAt, at, s) && elapsed < int64(s.TTL)*1000
	for _, d := range v.Devices {
		ips := eligible[d.ID]
		if len(ips) == 0 {
			continue
		}
		complete := fresh
		var total pair
		var measured bool
		row := perDevice{ID: d.ID}
		for _, ip := range ips {
			k := strings.ToLower(d.MAC) + "@" + ip
			next, ok := l.Totals[k]
			prev, had := m.byAddress[k]
			if ok != had {
				// Adding or losing one address must not turn a partial sum
				// into a rate for the whole device.
				complete = false
			}
			if !ok {
				continue
			}
			current[k] = next
			if n, ok := l.Active[ip]; ok {
				if row.Flows == nil {
					row.Flows = new(int)
				}
				*row.Flows += n
			}
			if !complete {
				continue
			}
			diff := delta(&prev, &next)
			if diff == nil || diff.Upload > math.MaxUint64-total.Upload || diff.Download > math.MaxUint64-total.Download {
				complete = false
				continue
			}
			total.Upload += diff.Upload
			total.Download += diff.Download
			measured = true
		}
		if complete && measured {
			row.recordWindow(total, elapsed, at, previous[d.ID])
		}
		if row.WindowMS > 0 || row.Flows != nil {
			m.traffic = append(m.traffic, row)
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
	if e := current("devices"); e != nil {
		if m.devicesAt != e.ReceivedAt {
			var l ledger
			if json.Unmarshal(e.raw, &l) == nil {
				m.devices(e.ReceivedAt, sources["devices"], l, v)
			}
		}
	} else {
		m.devicesAt = 0
		m.byAddress = nil
		m.bindings = nil
		m.traffic = []perDevice{}
	}
	if m.devicesAt != 0 {
		m.reconcile(v, t)
	}
	if e := current("connections"); e != nil {
		at := e.ReceivedAt
		if sources["connections"].localView {
			// Polling the same signed file again is not a new counter sample.
			at = e.SampledAt
		}
		if m.proxyAt != at {
			m.proxy(at, sources["connections"], v.Proxy)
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
