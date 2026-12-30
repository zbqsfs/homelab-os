package projection

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

type addressMap struct {
	metadata
	Rows []struct {
		IP, Plan, Label string
		Fixed           *bool
		Mismatch        bool
		Devices         []endpoint
	}
}

type endpoint struct {
	MAC, Name, Alias, State, Hostname string
	Groups                            []string
	Sources                           stringList
	Expires, Since                    timestamp
	BridgeAge                         *float64 `json:"bridge_age"`
	Running                           bool
	NetworkConnected                  bool `json:"network_connected"`
	WirelessAbsent                    bool `json:"wifi_absent"`
	WiFi                              *struct{ AP, IP string }
	ManagedAP                         json.RawMessage `json:"managed_ap"`
	HA                                *struct {
		Name             string
		Available, Total *int
	}
}

type stringList []string

func (l *stringList) UnmarshalJSON(data []byte) error {
	var items []string
	if err := json.Unmarshal(data, &items); err != nil {
		var single string
		if json.Unmarshal(data, &single) != nil {
			return errInvalid
		}
		items = []string{single}
	}
	*l = textList(items)
	return nil
}

func (a *addressMap) read(data json.RawMessage) error {
	var x addressMap
	if decode(data, &x) != nil || x.Rows == nil || len(x.Rows) > 8192 {
		return errInvalid
	}
	total := 0
	for _, row := range x.Rows {
		total += len(row.Devices)
		if validIP(row.IP) == "" || total > 16384 {
			return errInvalid
		}
	}
	*a = x
	return nil
}

func newDevice(mac string) *Device {
	return &Device{ID: "device:" + mac, MAC: mac, Addresses: []string{}, Sources: []string{}, Groups: []string{}, Status: "unknown"}
}

func (ep endpoint) historical() bool {
	return len(ep.Sources) > 0 && slices.IndexFunc(ep.Sources, func(src string) bool { return src != "history" }) == -1
}
func (ep endpoint) present() bool {
	// A DHCP reservation, active lease, HA availability, STALE neighbour
	// or merely a running process cannot independently establish presence.
	return strings.EqualFold(ep.State, "REACHABLE") ||
		ep.BridgeAge != nil && *ep.BridgeAge >= 0 && *ep.BridgeAge <= 30 ||
		ep.Running && ep.NetworkConnected ||
		ep.WiFi != nil && safeText(ep.WiFi.AP) != "" && !ep.WirelessAbsent
}

func (ep endpoint) ap(ip string) *AP {
	var info struct {
		ID, Name string
		Online   *bool
	}
	if string(ep.ManagedAP) != "true" && (len(ep.ManagedAP) == 0 || string(ep.ManagedAP) == "false" || string(ep.ManagedAP) == "null" || decode(ep.ManagedAP, &info) != nil) {
		return nil
	}
	id := macID(ep.MAC)
	if idPattern.MatchString(info.ID) {
		id = info.ID
	}
	if id == "" {
		return nil
	}
	item := AP{ID: "ap:" + id, MAC: macID(ep.MAC), IP: ip, Name: cmp.Or(safeText(info.Name), safeText(ep.Name), id), Status: "unknown", Radios: []Radio{}}
	switch {
	case info.Online != nil && !*info.Online:
		item.Status = "offline"
	case info.Online != nil && *info.Online, strings.EqualFold(ep.State, "online"), ep.present():
		item.Status = "online"
	case strings.EqualFold(ep.State, "offline"):
		item.Status = "offline"
	}
	return &item
}

type identities struct {
	all    map[string]*Device
	alias  map[string]string
	byAP   map[string]string
	apIDs  map[string]string
	owners map[string]string
}

func (idx *identities) get(mac string) *Device {
	if idx.all[mac] == nil {
		idx.all[mac] = newDevice(mac)
	}
	return idx.all[mac]
}
func (idx *identities) record(d *Device, ip string) {
	d.Addresses = uniqueAdd(d.Addresses, ip)
	if old := idx.owners[ip]; old != "" && old != d.MAC {
		idx.all[old].Conflict = true
		d.Conflict = true
	}
	idx.owners[ip] = d.MAC
}

// A supplementary source can confirm the same IP/MAC, never a sibling
// address of this device.
func (idx *identities) confirm(d *Device, ip string) {
	idx.record(d, ip)
	for i, rec := range d.AddressHistory {
		if !rec.Historical && rec.IP == ip {
			d.AddressHistory[i].present = true
		}
	}
}
func (idx *identities) addAP(v *View, a AP) {
	if a.MAC != "" {
		if idx.byAP[a.MAC] != "" {
			return
		}
		idx.byAP[a.MAC] = a.ID
	}
	if _, ok := idx.apIDs[a.ID]; ok {
		return
	}
	idx.apIDs[a.ID] = a.MAC
	v.APs = append(v.APs, a)
}
func (idx *identities) homeport(v *View, x addressMap, now time.Time) {
	counts := make(map[string]int)
	for _, row := range x.Rows {
		ip := validIP(row.IP)
		for _, ep := range row.Devices {
			if !ep.historical() {
				counts[ip]++
			}
		}
	}
	for _, row := range x.Rows {
		ip := validIP(row.IP)
		for _, ep := range row.Devices {
			mac := macID(ep.MAC)
			// Keep the planning row separate from device identity. A partial or
			// absent MAC never yields an IP-derived device, policy or flow owner.
			if mac == "" {
				continue
			}
			d := idx.get(mac)
			hist := ep.historical()
			rec := AddressRecord{IP: ip, Plan: safeText(row.Plan), Label: safeText(row.Label), Fixed: row.Fixed, Historical: hist,
				Since: int64(ep.Since), Sources: textList(ep.Sources), LeaseUntil: int64(ep.Expires), Conflict: row.Mismatch,
				present: ep.present(), published: ep.present(), ambiguous: counts[ip] != 1}
			d.AddressHistory = append(d.AddressHistory, rec)
			if hist {
				continue
			}
			idx.record(d, ip)
			d.Conflict = d.Conflict || row.Mismatch
			d.Plan = cmp.Or(d.Plan, rec.Plan)
			if row.Fixed != nil && (d.Fixed == nil || *row.Fixed) {
				d.Fixed = row.Fixed
			}
			d.Groups = textList(append(d.Groups, ep.Groups...))
			d.Sources = textList(append(d.Sources, ep.Sources...))
			if ep.HA != nil {
				if ep.HA.Available != nil && ep.HA.Total != nil && *ep.HA.Available >= 0 && *ep.HA.Total >= *ep.HA.Available {
					d.HAAvailable, d.HATotal = ep.HA.Available, ep.HA.Total
				}
			}
			if ep.Alias != "" {
				idx.alias[mac] = safeText(ep.Alias)
			}
			d.Name = cmp.Or(d.Name, safeText(ep.Name), safeText(ep.Hostname))
			if ep.HA != nil {
				d.Name = cmp.Or(d.Name, safeText(ep.HA.Name))
			}
			if int64(ep.Expires) > now.UnixMilli() {
				d.LeaseUntil = max(d.LeaseUntil, int64(ep.Expires))
			}
			if ep.present() {
				d.Status = "online"
				d.LastSeen = int64(x.Updated)
			}
			if ep.WiFi != nil && !ep.WirelessAbsent {
				ap := safeText(ep.WiFi.AP)
				if d.AP != "" && ap != "" && ap != d.AP {
					d.Conflict = true
				}
				d.AP = cmp.Or(ap, d.AP)
			}
			if a := ep.ap(ip); a != nil {
				idx.addAP(v, *a)
				if a.Status == "online" {
					d.AddressHistory[len(d.AddressHistory)-1].present = true
					d.Status = "online"
					d.LastSeen = int64(x.Updated)
				}
			}
		}
	}
}

func (s *sources) devices(v *View, now time.Time) {
	idx := identities{all: map[string]*Device{}, alias: map[string]string{}, byAP: map[string]string{}, apIDs: map[string]string{}, owners: map[string]string{}}
	ac := s.ac
	if ac.Controller.ID != "" {
		v.Nodes = append(v.Nodes, Node{ID: "ac:" + ac.Controller.ID, Name: ac.Controller.Name, Kind: "ac", IP: ac.Controller.IP, Status: "online"})
	}
	for _, a := range ac.APs {
		idx.addAP(v, a)
	}
	idx.homeport(v, s.ips, now)
	apName := map[string]string{}
	for _, a := range v.APs {
		if _, ok := apName[a.Name]; ok {
			apName[a.Name] = ""
		} else {
			apName[a.Name] = a.ID
		}
		v.Nodes = append(v.Nodes, Node{ID: a.ID, Name: a.Name, Kind: "ap", Status: a.Status, IP: a.IP, Model: a.Model})
	}
	for _, a := range ac.APs {
		v.link("ac:"+ac.Controller.ID, a.ID, "manages", "ac", "observed")
	}
	for _, c := range ac.Clients {
		d := idx.get(c.MAC)
		d.Sources = uniqueAdd(d.Sources, "ac")
		if c.IP != "" {
			idx.confirm(d, c.IP)
		}
		if d.AP != "" && d.AP != c.apName {
			d.Conflict = true
		}
		d.APID, d.AP = c.APID, c.apName
		d.Band, d.SSID, d.RSSI, d.ConnectedSeconds = c.Band, c.SSID, c.RSSI, c.ConnectedSeconds
		d.Status = "online"
		d.LastSeen = max(d.LastSeen, int64(ac.Updated))
	}
	for _, row := range s.nas.Containers {
		if m := macID(row.MAC); row.Network == "macvlan" && row.IP != "" && m != "" && row.Status == "running" && row.Connected {
			d := idx.get(m)
			idx.confirm(d, row.IP)
			d.Name = cmp.Or(d.Name, row.Name)
			d.Sources = uniqueAdd(d.Sources, "nas")
			d.Status = "online"
			d.LastSeen = max(d.LastSeen, int64(s.nas.Updated))
		}
	}
	for mac, d := range idx.all {
		d.Name = cmp.Or(idx.alias[mac], d.Name, mac)
		if d.Conflict {
			d.Status = "conflict"
		}
		src := "ac"
		if d.APID == "" && d.AP != "" {
			d.APID = apName[d.AP]
			src = "ips"
		}
		v.Devices = append(v.Devices, *d)
		if idx.byAP[mac] != "" || ac.Controller.MAC == mac {
			continue
		}
		node := Node{ID: d.ID, Name: d.Name, Kind: "device", Status: d.Status}
		if len(d.Addresses) == 1 && !d.Conflict {
			node.IP = d.Addresses[0]
		}
		v.Nodes = append(v.Nodes, node)
		if !d.Conflict {
			v.link(d.APID, d.ID, "associated", src, "observed")
		}
	}
	slices.SortFunc(v.Devices, func(a, b Device) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(v.Nodes, func(a, b Node) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(v.Edges, func(a, b Edge) int { return cmp.Compare(a.To, b.To) })
}
