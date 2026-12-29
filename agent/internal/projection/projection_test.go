package projection

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

var clock = time.Unix(1767225600, 0)

func fixture(t *testing.T, name string) json.RawMessage {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func inputs(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	var in map[string]json.RawMessage
	if err := json.Unmarshal(fixture(t, "inputs"), &in); err != nil {
		t.Fatal(err)
	}
	return in
}
func project(t *testing.T, in map[string]json.RawMessage) View {
	t.Helper()
	v, err := BuildWithHosts(in, clock, []string{"books.home.example", "search.home.example"})
	if err != nil {
		t.Fatal(err)
	}
	return v
}
func device(t *testing.T, v View, name string) Device {
	t.Helper()
	for _, d := range v.Devices {
		if d.Name == name {
			return d
		}
	}
	t.Fatalf("device not found: %q", name)
	return Device{}
}
func node(t *testing.T, v View, id string) Node {
	t.Helper()
	for _, n := range v.Nodes {
		if n.ID == id {
			return n
		}
	}
	t.Fatalf("node not found: %q", id)
	return Node{}
}
func TestNormalizedSources(t *testing.T) {
	in := inputs(t)
	for name, raw := range in {
		if err := Validate(name, raw); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if at, ok := SampleTime(name, raw); ok && !at.Equal(clock) {
			t.Errorf("%s: wrong time unit %s", name, at)
		}
	}
	v := project(t, in)
	if len(v.Devices) != 8 || len(v.APs) != 2 || len(v.APs[0].Radios) != 2 {
		t.Fatal("incomplete or duplicated devices")
	}
	a, b := device(t, v, "Tablet"), device(t, v, "Notebook")
	if a.APID != "ap:north" || *a.RSSI != -54 || a.Band != "5 GHz" || b.APID != "ap:south" || *b.ConnectedSeconds != 469 ||
		*v.APs[0].Clients != 1 || *v.APs[1].Clients != 1 || a.LastSeen != clock.UnixMilli() {
		t.Fatal("association mismatch", a, b)
	}
	for _, name := range []string{"Sensor", "Spare"} {
		if d := device(t, v, name); d.Status != "unknown" {
			t.Fatal("weak evidence", d)
		}
	}
	if *device(t, v, "Sensor").HATotal != 4 {
		t.Fatal("HA summary")
	}
	if d := device(t, v, "Index"); d.Status != "online" {
		t.Fatal("macvlan", d)
	}
	if device(t, v, "Lab Host").Status != "online" {
		t.Fatal("fresh neighbour")
	}
	raw, err := json.Marshal(v)
	if err != nil || strings.Contains(string(raw), ":null") {
		t.Fatal("empty arrays must use []", err)
	}
}

func TestHomeportOnly(t *testing.T) {
	in := inputs(t)
	v := project(t, map[string]json.RawMessage{"ips": in["ips"]})
	d := device(t, v, "Tablet")
	if len(v.APs) != 2 || d.APID == "" || d.Status != "online" || d.Band != "" || d.RSSI != nil || *d.Fixed || v.APs[0].Clients != nil {
		t.Fatal("homeport view", d)
	}
	if len(v.Rooms) > 0 || len(v.Bluetooth) > 0 {
		t.Fatal("invented HA detail")
	}
}

func TestAddressOwnership(t *testing.T) {
	in := map[string]json.RawMessage{"ips": json.RawMessage(`{
  "updated":1767225600,"rows":[
   {"ip":"192.0.2.111","devices":[{"mac":"02:00:00:00:00:01","name":"same","sources":"history","state":"REACHABLE"},
       {"mac":"02:00:00:00:00:02","name":"same","alias":"preferred","sources":["dhcp","manual"],"state":"STALE"}]},
   {"ip":"192.0.2.112","devices":[{"mac":"02-00-00-00-00-02","name":"same","bridge_age":23.2}]},
   {"ip":"192.0.2.113","devices":[{"mac":"02:00:00:00:00:03","name":"same","running":true},{"mac":"02:00:00:00:00:04","name":"same"}]},
   {"ip":"192.0.2.114","devices":[{"mac":"02:00:00","name":"same"},{"mac":"ff:ff:ff:ff:ff:ff"}]},
   {"ip":"192.0.2.115","devices":[{"mac":"02:00:00:00:00:05","name":"same","wifi":{"ap":"A"},"wifi_absent":true,"running":true}]}
  ]}`)}
	v := project(t, in)
	if len(v.Devices) != 5 || v.Devices[0].Status != "unknown" || len(v.Devices[0].Addresses) > 0 || !v.Devices[0].AddressHistory[0].Historical {
		t.Fatal("historical ownership", v.Devices)
	}
	d := device(t, v, "preferred")
	if len(d.Addresses) != 2 || d.Status != "online" || d.Conflict || !slices.Equal(d.Sources, []string{"dhcp", "manual"}) {
		t.Fatal(d)
	}
	if !v.Devices[2].Conflict || !v.Devices[3].Conflict || v.Devices[4].Status != "unknown" {
		t.Fatal("missing conflict or false online")
	}
}
func TestSLP(t *testing.T) {
	raw := fixture(t, "slp")
	v := project(t, map[string]json.RawMessage{"ac": raw})
	a := v.APs[1]
	d := v.Devices[0]
	if a.Name != "Lab A" || a.Status != "online" || a.Model != "FIT-A" || v.APs[0].Status != "offline" || a.Radios[1].SSIDs[0] != "Lab%20A" {
		t.Fatal("SLP inventory wrong", a)
	}
	if d.APID != a.ID || d.Band != "5GHz" || *d.RSSI != -60 || *d.ConnectedSeconds != 87 {
		t.Fatal("SLP association", d)
	}
	output, e := json.Marshal(v)
	if e != nil || strings.Contains(string(output), "redaction-fixture") {
		t.Fatal("unapproved field leaked")
	}
	for from, to := range map[string]string{
		`"offset":1`:          `"offset":0`,
		`"client_online":"1"`: `"client_online":"2"`,
		`"ap_online":"1"`:     `"ap_online":"2"`,
		`"ap_name":"Lab%20A"`: `"ap_name":"B"`,
		`"method":"get"`:      `"method":"set"`,
		`"apmng_client"`:      `"host_management"`,
		`"status":"2"`:        `"status":"3"`,
		`"entry_id":"a"`:      `"entry_id":"b"`,
		`"total":2`:           `"total":3`,
	} {
		corrupted := strings.Replace(string(raw), from, to, 1)
		if err := Validate("ac", json.RawMessage(corrupted)); err == nil {
			t.Errorf("accepted invalid AC sample: %s", from)
		}
	}
	denied := strings.Replace(string(raw), `"pages":`, `"auth":"denied","pages":`, 1)
	if !errors.Is(Validate("ac", json.RawMessage(denied)), ErrAuth) {
		t.Fatal("did not surface collector authentication failure")
	}
}

func TestIndependentFailure(t *testing.T) {
	in := inputs(t)
	in["ips"] = json.RawMessage(`{"stale":true,"updated":1767225600,"rows":[]}`)
	in["ac"] = json.RawMessage(strings.Replace(string(in["ac"]), "02:00:00:00:01:22", "02:00:00:00:01:21", 1))
	in["nas"] = json.RawMessage(`{"version":1,"updated":1767225600,"hosts":[{"id":"private-secret"}]}`)
	v, err := Build(in, clock)
	if !errors.Is(err, ErrStale) || !strings.Contains(err.Error(), "ac:") || strings.Contains(err.Error(), "private-secret") {
		t.Fatal("error attribution", err)
	}
	if len(v.APs) > 0 || len(v.Devices) > 0 || len(v.Containers) > 0 || len(v.Rooms) != 3 || len(v.Proxy.Groups) != 3 {
		t.Fatal("bad source leaked or broke independent source")
	}
}
