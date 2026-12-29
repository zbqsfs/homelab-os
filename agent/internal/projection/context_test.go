package projection

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestServiceMembershipAndPrivacy(t *testing.T) {
	in := inputs(t)
	v := project(t, in)
	if len(v.Containers) != 4 || len(v.Services) != 3 || len(v.Services[0].ContainerIDs) != 2 || v.Services[0].Status != "up" ||
		v.Services[0].CheckedAt != 1767225500000 || v.Services[1].Status != "paused" || v.Services[2].Status != "unknown" {
		t.Fatal(v.Services)
	}
	if !v.Containers[3].Standby || v.Containers[3].Status != "exited" || node(t, v, "service:sensor").ParentID != "vm:automation" ||
		node(t, v, "device:02:00:00:00:10:30").ParentID != "container:index" {
		t.Fatal("wrong service or container mapping")
	}
	if v.Services[0].URL != "https://books.home.example/" {
		t.Fatal("allowlisted URL missing")
	}
	for _, bad := range []string{
		"https://bad.example/", "https://books.home.example:8443/", "https://books.home.example.invalid/", "https://books.home.example/?key=redaction-fixture",
		"https://redaction-fixture@books.home.example/", "https://books.home.example/#token", "http://books.home.example/", "https://books.home.example/subscribe", "https://books.home.example/%75i",
	} {
		if serviceURL(bad, []string{"books.home.example"}) != "" {
			t.Fatal("unsafe link allowed")
		}
	}
	in["nav"] = json.RawMessage(`{"services":[
  {"id":"x","visible":true,"display_only":true,"url":"https://books.home.example/","callback":"redaction-fixture"},
  {"id":"inactive","visible":false,"url":"https://books.home.example/","name":"redaction-fixture"},
  {"id":"undocumented","url":"https://books.home.example/"}]}`)
	in["nas"] = json.RawMessage(strings.Replace(string(in["nas"]), `"id":"index"`, `"id":"index","environment":{"x":"redaction-fixture"},"logs":"redaction-fixture"`, 1))
	v = project(t, in)
	out, err := json.Marshal(v)
	if err != nil || len(v.Services) != 2 || v.Services[0].URL != "" || v.Services[1].URL != "" || strings.Contains(string(out), "redaction-fixture") {
		t.Fatal("private field leakage")
	}
}

func TestHardwareMapping(t *testing.T) {
	in := inputs(t)
	in["topology"] = json.RawMessage(`{"nodes":[
 {"id":"pve:compute","name":"declared","kind":"host","parentId":"vm:edge"},
 {"id":"vm:edge","name":"static","kind":"vm"},
 {"id":"gateway-switch","name":"Local switch","kind":"switch","status":"online","cpu":7},
 {"id":"ap:north","name":"North","kind":"ap","parentId":"gateway-switch"}]}`)
	v := project(t, in)
	if n := node(t, v, "pve:compute"); n.Name == "declared" || n.ParentID != "" || *n.CPU != 17.6 {
		t.Fatal("dynamic data overridden or cycle", n)
	}
	if n := node(t, v, "gateway-switch"); n.Status != "unknown" || n.CPU != nil {
		t.Fatal("static node made live", n)
	}
	if node(t, v, "pve-if:guest").SpeedMbps != nil || *node(t, v, "pve-if:uplink").SpeedMbps != 2500 || node(t, v, "vmm:archiver").ParentID != "nas:files" {
		t.Fatal("interface or isolated VMM")
	}
	if len(v.Volumes) != 2 || v.Volumes[0].HostID != "pve:compute" || v.Volumes[1].HostID != "nas:files" {
		t.Fatal("volume attribution")
	}
	count := 0
	for _, n := range v.Nodes {
		if n.ID == "ap:north" {
			count++
		}
	}
	if count != 1 {
		t.Fatal("duplicate AP node")
	}
	for _, bad := range []string{
		`{"nodes":[{"id":"x","name":"X","kind":"host","parentId":"x"}]}`,
		`{"nodes":[{"id":"x","name":"X","kind":"host"},{"id":"x","name":"Y","kind":"vm"}]}`,
		`{"nodes":[{"id":"x","name":"X","kind":"host","parentId":"y"},{"id":"y","name":"Y","kind":"vm","parentId":"x"}]}`,
		`{"nodes":[],"edges":[{"from":"x","to":"y","kind":"hosts"}]}`,
	} {
		if Validate("topology", json.RawMessage(bad)) == nil {
			t.Fatal("accepted invalid topology")
		}
	}
}
func TestAutomation(t *testing.T) {
	in := inputs(t)
	in["ha"] = json.RawMessage(strings.Replace(string(in["ha"]), `"status":"unavailable"`, `"status":"unavailable","presence":true`, 1))
	v := project(t, map[string]json.RawMessage{"ha": in["ha"]})
	if len(v.Devices) > 0 || len(v.Rooms) != 3 || len(v.Bluetooth) != 1 || v.Bluetooth[0].RoomID != v.Rooms[0].ID ||
		!*v.Rooms[0].Presence || *v.Rooms[1].Presence || *v.Rooms[1].Lux != 0 || v.Rooms[2].Presence != nil || v.Rooms[0].UpdatedAt != 1767225599000 {
		t.Fatal("invalid room state or BLE as LAN", v.Rooms)
	}
}
func TestMihomo(t *testing.T) {
	in := inputs(t)
	v := project(t, in)
	p := v.Proxy
	if p.Mode != "rule" || len(p.Groups) != 3 || !slices.Equal(p.Groups[1].Chain, []string{"Main", "Fallback", "Edge A"}) || *p.Groups[1].DelayMS != 33 ||
		p.Connections[0].Chain[0] != "Edge B" || p.Connections[0].Kind != "proxy" || p.Connections[1].Kind != "direct" || p.Connections[0].DeviceID != device(t, v, "Tablet").ID || p.Connections[1].DeviceID != "" {
		t.Fatal(p)
	}
	in["ips"] = json.RawMessage(strings.Replace(string(in["ips"]), "1767225000", "1767225599", 1))
	in["connections"] = json.RawMessage(strings.Replace(string(in["connections"]), `"sourceIP":"192.0.2.121"`, `"sourceIP":"192.0.2.121","host":"redaction-fixture","destinationIP":"203.0.113.8"`, 1))
	v = project(t, in)
	out, e := json.Marshal(v.Proxy)
	if e != nil || v.Proxy.Connections[0].DeviceID != "" || strings.Contains(string(out), "203.0.113.8") || strings.Contains(string(out), "redaction-fixture") {
		t.Fatal("old flow reassigned or sensitive field exposed")
	}
	in["proxies"] = json.RawMessage(`{"proxies":{
  "GLOBAL":{"all":["B","A","C"],"now":"A"},
  "A":{"type":"Selector","all":["B"],"now":"B"},"B":{"type":"Fallback","all":["A"],"now":"A"},
  "C":{"all":["absent"],"now":"absent"}}}`)
	v = project(t, in)
	if len(v.Proxy.Groups) != 4 || v.Proxy.Groups[1].Name != "B" || v.Proxy.Groups[1].Status != "cycle" || v.Proxy.Groups[3].Status != "missing" || v.Proxy.Connections[0].Kind != "unknown" {
		t.Fatal("cyclic, missing or stale group", v.Proxy)
	}
	in["connections"] = json.RawMessage(`{"connections":[{"id":"a","chains":["REJECT"],"upload":0,"download":0},{"id":"b","upload":0,"download":0}]}`)
	v = project(t, in)
	if v.Proxy.Connections[0].Kind != "reject" || v.Proxy.Connections[1].Kind != "unknown" || v.Proxy.DownloadTotal != nil {
		t.Fatal(v.Proxy)
	}
}
func TestInvalidData(t *testing.T) {
	for k, datum := range map[string]string{
		"ips":         `{"updated":10,"rows":[]}`,
		"ha":          `{"version":1,"updated":1767225600,"bluetooth":[{"id":"tag","roomId":"absent"}]}`,
		"pve":         `{"version":1,"updated":1767225600,"hosts":[],"vms":[{"id":"1","hostId":"unknown","name":"VM"}]}`,
		"nas":         `{"version":1,"updated":1767225600,"hosts":[{"id":"storage","name":"Lab","cpu":1000}]}`,
		"connections": `{"connections":[{"id":"a","download":9}]}`,
		"configs":     `{"mode":"strange"}`,
		"version":     `{}`,
		"proxies":     `{"proxies":null}`,
		"nav":         `{"services":[{"id":"x"},{"id":"x"}]}`,
		"status":      `{"services":[{"id":""}]}`,
		"inspect":     `{}`,
	} {
		if Validate(k, json.RawMessage(datum)) == nil {
			t.Errorf("invalid %s data accepted", k)
		}
	}
}

func TestSeparateMacvlanEndpoints(t *testing.T) {
	in := inputs(t)
	in["ips"] = json.RawMessage(strings.Replace(string(in["ips"]), `"rows": [`, `"rows": [
    {"ip":"192.0.2.31","plan":"other","devices":[{"mac":"02:00:00:00:10:31","name":"Other","sources":["macvlan"],"running":true,"network_connected":true}]},`, 1))
	in["nas"] = json.RawMessage(strings.Replace(string(in["nas"]), `"containers":[`, `"containers":[
    {"id":"peer","name":"search-box","hostId":"files","project":"another","service":"index","status":"running","network":"macvlan","ip":"192.0.2.31","mac":"02:00:00:00:10:31"},`, 1))
	v := project(t, in)
	if len(v.Containers) != 5 || len(v.Services) != 3 || node(t, v, "device:02:00:00:00:10:30").ParentID != "container:index" || node(t, v, "device:02:00:00:00:10:31").ParentID != "container:peer" {
		t.Fatal("independent endpoints merged or service invented")
	}
}
