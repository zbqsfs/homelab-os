package nettrial

import (
	"strings"
	"testing"
	"time"
)

func TestLabInputs(t *testing.T) {
	base := Request{MAC: "02:00:00:00:00:a1", IPv4: "192.0.2.10", IPv6: "2001:db8:1::10", Protected: []string{"02:00:00:00:00:b1"}, Online: true, Seconds: 20}
	now := time.Unix(1767225600, 0)
	for _, action := range []string{"pause", "quota", "schedule", "download", "upload", "role", "isolate", "dns", "dhcp", "forward"} {
		t.Run(action, func(t *testing.T) {
			q := base
			q.Action = action
			switch action {
			case "quota":
				u := int64(1000000000)
				q.Quota = 1
				q.Used = &u
			case "schedule":
				q.Mask = []uint32{1 << 8, 1 << 8, 1 << 8, 1 << 8, 1 << 8, 1 << 8, 1 << 8}
			case "download", "upload":
				q.Mbps = 2
			case "isolate", "role":
				q.Role = "iot"
			case "dns":
				q.Domain = "internal.test"
			case "forward":
				q.Port = 50100
			}
			p, e := Build(q, now)
			if e != nil || p.Production || p.Change == "" && (!strings.Contains(p.Rules, "timeout 20s") || !strings.Contains(p.Rules, "ip6 ")) {
				t.Fatal(e, p)
			}
			for _, change := range []func(*Request){
				func(r *Request) { r.Online = false }, func(r *Request) { r.Conflict = true }, func(r *Request) { r.Occupied = true },
				func(r *Request) { r.MAC = r.Protected[0] }, func(r *Request) { r.IPv4 = "127.0.0.1" }, func(r *Request) { r.IPv6 = "::1" },
				func(r *Request) { r.Seconds = 0 }, func(r *Request) { r.Domain = "bad\n.test" }, func(r *Request) { r.Action = "exec" },
			} {
				bad := q
				change(&bad)
				if _, err := Build(bad, now); err == nil {
					t.Fatal("unsafe policy")
				}
			}
		})
	}
}
