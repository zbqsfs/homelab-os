package projection

import (
	"cmp"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

type resource struct {
	Node
	HostID   string `json:"hostId"`
	VMID     string `json:"vmId"`
	BridgeID string `json:"bridgeId"`
}
type inventory struct {
	metadata
	Version    int        `json:"version"`
	Hosts      []resource `json:"hosts"`
	VMs        []resource `json:"vms"`
	Interfaces []resource `json:"interfaces"`
	Volumes    []Volume   `json:"volumes"`
	Containers []struct {
		Container
		MAC       string `json:"mac"`
		Connected bool   `json:"networkConnected"`
	} `json:"containers"`
}

func normalizeState(s string) string {
	state := strings.ToLower(safeText(s))
	switch state {
	case "active", "online", "offline", "running", "stopped", "exited", "paused", "restarting", "dead", "created", "up", "down", "ok", "error", "failed", "healthy", "unhealthy", "degraded", "unavailable", "available", "disabled", "stale", "starting", "standby", "no_update":
		return state
	}
	return "unknown"
}

type uniqueIDs map[string]bool

func (ids uniqueIDs) add(id string) bool {
	if !idPattern.MatchString(id) || ids[id] {
		return false
	}
	ids[id] = true
	return true
}

func (x *inventory) read(src string, data json.RawMessage) error {
	var r inventory
	if decode(data, &r) != nil || r.Version != 1 || r.Hosts == nil || src == "pve" && r.Containers != nil {
		return errInvalid
	}
	hosts := uniqueIDs{}
	guests := map[string]string{}
	bridges := map[string]string{}
	for _, h := range r.Hosts {
		if !hosts.add(h.ID) || !h.valid() {
			return errInvalid
		}
	}
	for _, vm := range r.VMs {
		if !hosts[vm.HostID] || !vm.valid() || guests[vm.ID] != "" {
			return errInvalid
		}
		guests[vm.ID] = vm.HostID
	}
	ports := uniqueIDs{}
	for _, p := range r.Interfaces {
		if !hosts[p.HostID] || !ports.add(p.ID) || !p.valid() {
			return errInvalid
		}
		if p.Kind == "bridge" {
			if p.BridgeID != "" || p.VMID != "" {
				return errInvalid
			}
			bridges[p.ID] = p.HostID
		}
	}
	for _, p := range r.Interfaces {
		if p.VMID != "" && guests[p.VMID] != p.HostID || p.BridgeID != "" && bridges[p.BridgeID] != p.HostID {
			return errInvalid
		}
	}
	disks := uniqueIDs{}
	for i, item := range r.Volumes {
		if !hosts[item.HostID] || !disks.add(item.ID) || safeText(item.Name) == "" || !idPattern.MatchString(item.Kind) || exceeds(item.Used, item.Total) {
			return errInvalid
		}
		r.Volumes[i].ID = src + "-volume:" + item.ID
		r.Volumes[i].HostID = src + ":" + item.HostID
		r.Volumes[i].Status = normalizeState(item.Status)
	}
	containers := uniqueIDs{}
	for i := range r.Containers {
		c := &r.Containers[i].Container
		if !hosts[c.HostID] || !containers.add(c.ID) || safeText(c.Name) == "" {
			return errInvalid
		}
		c.ID = "container:" + c.ID
		c.HostID = src + ":" + c.HostID
		c.Project, c.Service = safeText(c.Project), safeText(c.Service)
		c.Status = normalizeState(c.Status)
		if c.Health != "" {
			c.Health = normalizeState(c.Health)
		}
		switch c.Network {
		case "macvlan":
			c.IP = validIP(c.IP)
		case "bridge", "host", "none", "ipvlan", "overlay":
			c.IP = ""
		default:
			c.Network = ""
			c.IP = ""
		}
		c.Ports = slices.DeleteFunc(textList(c.Ports), func(s string) bool { return !publishedPort.MatchString(s) })
	}
	*x = r
	return nil
}

var publishedPort = regexp.MustCompile("^[0-9]{1,5}(/(tcp|udp))?$")

func exceeds(n, max *uint64) bool { return n != nil && max != nil && *n > *max }

func (r resource) valid() bool {
	return idPattern.MatchString(r.ID) && safeText(r.Name) != "" && (r.CPU == nil || *r.CPU >= 0 && *r.CPU <= 100) && !exceeds(r.MemoryUsed, r.MemoryTotal)
}

func (r resource) project(prefix, kind string) Node {
	n := r.Node
	n.ID = prefix + ":" + r.ID
	n.Kind = kind
	n.Model = safeText(n.Model)
	n.IP = validIP(n.IP)
	n.ParentID = ""
	n.Status = normalizeState(r.Status)
	if kind != "interface" || n.SpeedMbps != nil && *n.SpeedMbps == 0 {
		n.SpeedMbps = nil
	}
	return n
}

func (s *sources) infrastructure(v *View) {
	for _, inv := range []struct {
		src, vm string
		data    inventory
	}{{"pve", "vm", s.pve}, {"nas", "vmm", s.nas}} {
		src := inv.src
		for _, h := range inv.data.Hosts {
			v.Nodes = append(v.Nodes, h.project(src, "host"))
		}
		for _, vm := range inv.data.VMs {
			node := vm.project(inv.vm, "vm")
			v.Nodes = append(v.Nodes, node)
			v.link(src+":"+vm.HostID, node.ID, "hosts", src, "observed")
		}
		for _, p := range inv.data.Interfaces {
			kind := "interface"
			if p.Kind == "bridge" {
				kind = "bridge"
			}
			node := p.project(src+"-if", kind)
			parent := src + ":" + p.HostID
			if p.VMID != "" {
				parent = inv.vm + ":" + p.VMID
			}
			v.Nodes = append(v.Nodes, node)
			v.link(parent, node.ID, "owns", src, "observed")
			if p.BridgeID != "" {
				v.link(src+"-if:"+p.BridgeID, node.ID, "bridges", src, "observed")
			}
		}
		v.Volumes = append(v.Volumes, inv.data.Volumes...)
	}
	for _, row := range s.nas.Containers {
		c := row.Container
		v.Containers = append(v.Containers, c)
		v.Nodes = append(v.Nodes, Node{ID: c.ID, Name: c.Name, Status: c.Status, IP: c.IP, Kind: "container"})
		v.link(c.HostID, c.ID, "hosts", "nas", "observed")
		if m := macID(row.MAC); c.Network == "macvlan" && m != "" {
			v.link(c.ID, "device:"+m, "endpoint", "nas", "observed")
		}
	}
	v.Rooms = append(v.Rooms, s.ha.Rooms...)
	v.Bluetooth = append(v.Bluetooth, s.ha.Bluetooth...)
}

type automation struct {
	Version   int         `json:"version"`
	Rooms     []Room      `json:"rooms"`
	Bluetooth []Bluetooth `json:"bluetooth"`
}

func (a *automation) read(data json.RawMessage) error {
	var x automation
	if decode(data, &x) != nil || x.Version != 1 || x.Rooms == nil && x.Bluetooth == nil {
		return errInvalid
	}
	rooms, devices := uniqueIDs{}, uniqueIDs{}
	for i := range x.Rooms {
		r := &x.Rooms[i]
		if !rooms.add(r.ID) || safeText(r.Name) == "" || r.Lux != nil && *r.Lux < 0 {
			return errInvalid
		}
		r.ID = "room:" + r.ID
		r.Status = normalizeState(r.Status)
		if r.UpdatedAt > 0 {
			ts := timestamp(0)
			b, err := json.Marshal(r.UpdatedAt)
			if err != nil || ts.UnmarshalJSON(b) != nil {
				return errInvalid
			}
			r.UpdatedAt = int64(ts)
		}
		if r.Status != "available" {
			r.Presence = nil
			r.Lux = nil
		}
	}
	for i := range x.Bluetooth {
		b := &x.Bluetooth[i]
		if !devices.add(b.ID) || b.Battery != nil && (*b.Battery < 0 || *b.Battery > 100) {
			return errInvalid
		}
		b.Name = cmp.Or(safeText(b.Name), b.ID)
		b.ID = "ble:" + b.ID
		b.Status = normalizeState(b.Status)
		b.MAC = macID(b.MAC)
		b.Source = safeText(b.Source)
		if b.Status != "available" {
			b.Battery = nil
		}
		if b.RoomID != "" {
			if !rooms[b.RoomID] {
				return errInvalid
			}
			b.RoomID = "room:" + b.RoomID
		}
	}
	*a = x
	return nil
}
