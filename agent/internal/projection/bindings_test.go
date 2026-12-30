package projection

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	bindingEpoch int64 = 1767225600000
	bindingMAC         = "02:00:00:00:00:ab"
	bindingIP          = "192.0.2.15"
	bindingRow         = `{"ip":"192.0.2.15","devices":[{"mac":"02:00:00:00:00:ab","state":"REACHABLE","expires":1767229200}]}`
)

func bindingFixture(t *testing.T, row string, now, source, start int64, extra ...json.RawMessage) View {
	t.Helper()
	m := map[string]json.RawMessage{
		"connections": json.RawMessage(fmt.Sprintf(`{"connections":[{"id":"local","chains":["DIRECT"],"start":%d,"metadata":{"sourceIP":%q},"upload":10,"download":30}]}`, bindingEpoch+start, bindingIP)),
	}
	if row != "" {
		m["ips"] = json.RawMessage(fmt.Sprintf(`{"updated":%d,"rows":[%s]}`, bindingEpoch+source, row))
	}
	if len(extra) > 0 {
		m["ac"] = extra[0]
	}
	v, err := Build(m, time.UnixMilli(bindingEpoch+now))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func checkBinding(t *testing.T, v View, want string) {
	t.Helper()
	c := v.Proxy.Connections[0]
	id := ""
	if want != "" {
		id = "device:" + bindingMAC
	}
	if c.DeviceID != id || c.OwnerBasis != want || c.Kind != "direct" {
		t.Fatalf("wanted %s %s, got %+v", id, want, c)
	}
}

func trackBinding(t *testing.T, tracker *BindingTracker, row string, now, published, start int64, want string) {
	t.Helper()
	v := bindingFixture(t, row, now, published, start)
	tracker.Apply(&v, time.UnixMilli(bindingEpoch+now), bindingEpoch+published, bindingEpoch+published+150000, bindingEpoch+now)
	checkBinding(t, v, want)
	if want == "observed" && v.Devices[0].AddressHistory[0].Since != 0 {
		t.Fatal("lease start fabricated")
	}
}

func TestBindingObservedWindow(t *testing.T) {
	var b BindingTracker
	// Replayed publications, starts before or exactly at first observation,
	// and starts beyond the most recent positive publication are not bracketed.
	trackBinding(t, &b, bindingRow, 1000, 0, 1000, "")
	trackBinding(t, &b, bindingRow, 2500, 0, 2000, "")
	trackBinding(t, &b, bindingRow, 3200, 3000, 990, "")
	trackBinding(t, &b, bindingRow, 3300, 3000, 1000, "")
	trackBinding(t, &b, bindingRow, 3400, 3000, 1001, "observed")
	trackBinding(t, &b, bindingRow, 3500, 3000, 3000, "observed")
	trackBinding(t, &b, bindingRow, 3600, 3000, 3001, "")
	trackBinding(t, &b, bindingRow, 4000, 4000, 3001, "observed")
	trackBinding(t, &b, bindingRow, 5000, 4000, 3001, "observed")
}

func TestBindingDiscontinuity(t *testing.T) {
	other := strings.Replace(bindingRow, bindingMAC, "02:00:00:00:00:cd", 1)
	for _, tc := range []struct {
		name, row      string
		now, published int64
	}{
		{"missing", "", 3000, 3000},
		{"weak", strings.Replace(bindingRow, "REACHABLE", "STALE", 1), 3000, 3000},
		{"conflict", bindingRow + "," + other, 3000, 3000},
		{"reused", other, 3000, 3000},
		{"renewed", strings.Replace(bindingRow, "1767229200", "1767229300", 1), 3000, 3000},
		{"expired", strings.Replace(bindingRow, "1767229200", "1767225603", 1), 3000, 3000},
		{"missing-lease", strings.Replace(bindingRow, "1767229200", "0", 1), 3000, 3000},
		{"same-owner-duplicate", bindingRow + "," + bindingRow, 3000, 3000},
		{"source-backward", bindingRow, 3000, 900},
		{"clock-backward", bindingRow, 900, 900},
		{"future-publication", bindingRow, 3000, 3500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b BindingTracker
			trackBinding(t, &b, bindingRow, 1000, 1000, 1000, "")
			trackBinding(t, &b, bindingRow, 2000, 2000, 1500, "observed")
			trackBinding(t, &b, tc.row, tc.now, tc.published, 1500, "")
			trackBinding(t, &b, bindingRow, 4000, 4000, 1500, "")
			trackBinding(t, &b, bindingRow, 5000, 5000, 4500, "observed")
		})
	}
	var b BindingTracker
	trackBinding(t, &b, bindingRow, 1000, 1000, 1000, "")
	trackBinding(t, &b, bindingRow, 151000, 151000, 1500, "")
	trackBinding(t, &b, bindingRow, 152000, 152000, 151500, "observed")
}

func TestBindingExplicitStart(t *testing.T) {
	row := strings.Replace(bindingRow, `"state"`, `"since":1767225601,"state"`, 1)
	for _, tc := range []struct {
		name, row        string
		start, published int64
		basis            string
	}{
		{"before", row, 999, 2000, ""},
		{"exact", row, 1000, 2000, "since"},
		{"valid", row, 1200, 2000, "since"},
		{"flow-future", row, 3001, 2000, ""},
		{"start-after-publication", row, 1000, 900, ""},
		{"map-future", row, 1000, 3001, ""},
		{"expired-at-read", strings.Replace(row, "1767229200", "1767225603", 1), 1000, 2000, ""},
		{"duplicate", row + "," + row, 1000, 2000, ""},
		{"conflict", strings.Replace(row, `"ip"`, `"mismatch":true,"ip"`, 1), 1000, 2000, ""},
		{"historical", strings.Replace(row, `"mac"`, `"sources":["history"],"mac"`, 1), 1000, 2000, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := bindingFixture(t, tc.row, 3000, tc.published, tc.start)
			checkBinding(t, v, tc.basis)
		})
	}
	// The engine can refresh after a connection snapshot was taken. A start
	// inside that gap is still in the future relative to the flow sample.
	for _, flowAt := range []int64{1200, 3001} {
		v := bindingFixture(t, row, 3000, 2000, 1300)
		var b BindingTracker
		b.Apply(&v, time.UnixMilli(bindingEpoch+3000), bindingEpoch+2000, bindingEpoch+5000, bindingEpoch+flowAt)
		checkBinding(t, v, "")
	}
}

func TestBindingAddressPresence(t *testing.T) {
	row := strings.Replace(bindingRow, `"state":"REACHABLE"`, `"since":1767225601,"state":"STALE"`, 1)
	otherIP := "192.0.2.16"
	second := strings.Replace(bindingRow, bindingIP, otherIP, 1)
	v := bindingFixture(t, row+","+second, 3000, 2000, 1500)
	checkBinding(t, v, "")
	d := v.Devices[0]
	if d.Status != "online" || !slices.Equal(d.MeterAddresses(bindingEpoch+3000), []string{otherIP}) {
		t.Fatal("sibling address used as presence proof")
	}
	ac := func(ip, mac string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"version":1,"updated":1767225602,"controller":{"id":"lab","name":"Controller"},"summary":{"ap_number":1,"ap_online":1,"client_online":1},"aps":[{"id":"n","name":"North","status":"online"}],"clients":[{"apId":"n","mac":%q,"ip":%q}]}`, mac, ip))
	}
	v = bindingFixture(t, row, 3000, 2000, 1500, ac(otherIP, bindingMAC))
	checkBinding(t, v, "")
	if !slices.Equal(v.Devices[0].MeterAddresses(bindingEpoch+3000), []string{otherIP}) {
		t.Fatal("lost separately confirmed AC address")
	}
	v = bindingFixture(t, row, 3000, 2000, 1500, ac(bindingIP, bindingMAC))
	checkBinding(t, v, "since")
	d = v.Devices[0]
	if len(d.MeterAddresses(bindingEpoch+999)) != 0 || !slices.Equal(d.MeterAddresses(bindingEpoch+1000), []string{bindingIP}) || len(d.MeterAddresses(bindingEpoch+3600000)) != 0 {
		t.Fatal("invalid meter validity range")
	}
	v = bindingFixture(t, row, 3000, 2000, 1500, ac(bindingIP, "02:00:00:00:00:cd"))
	checkBinding(t, v, "")
	for _, d := range v.Devices {
		if !d.Conflict || len(d.MeterAddresses(bindingEpoch+3000)) != 0 {
			t.Fatal("conflicting AC address metered")
		}
	}
}
