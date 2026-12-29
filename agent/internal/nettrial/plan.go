// Package nettrial compiles isolated tests for one endpoint. No kernel or
// configuration writer is linked into the console. The Linux lab can only use
// documentation prefixes and fixed, private test interfaces.
package nettrial

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"homelab-agent/internal/policy"
)

type Request struct {
	Action    string   `json:"action"`
	MAC       string   `json:"mac"`
	IPv4      string   `json:"ipv4"`
	IPv6      string   `json:"ipv6"`
	Protected []string `json:"protected"`
	Conflict  bool     `json:"conflict"`
	Online    bool     `json:"online"`
	Seconds   int      `json:"seconds"`
	Mbps      int      `json:"mbps,omitempty"`
	Quota     int      `json:"quotaGB,omitempty"`
	Used      *int64   `json:"usedBytes,omitempty"`
	Mask      []uint32 `json:"weeklyMask,omitempty"`
	Role      string   `json:"role,omitempty"`
	Domain    string   `json:"domain,omitempty"`
	Port      int      `json:"port,omitempty"`
	Occupied  bool     `json:"occupied,omitempty"`
}
type Plan struct {
	Action     string `json:"action"`
	State      string `json:"state"`
	Scope      string `json:"scope"`
	Table      string `json:"table,omitempty"`
	Rules      string `json:"rules,omitempty"`
	Change     string `json:"change,omitempty"`
	Production bool   `json:"production"`
}

var invalid = errors.New("expected a single, online, unprotected lab endpoint with non-conflicting inputs")

func mac(s string) bool {
	v, e := net.ParseMAC(s)
	return e == nil && len(v) == 6 && v.String() == s && v[0]&3 == 2
}
func Build(q Request, now time.Time) (Plan, error) {
	ip4, err := netip.ParseAddr(q.IPv4)
	ip6, err6 := netip.ParseAddr(q.IPv6)
	if err != nil || err6 != nil || !netip.MustParsePrefix("192.0.2.0/24").Contains(ip4) || !netip.MustParsePrefix("2001:db8:1::/64").Contains(ip6) || ip4.As4()[3] < 10 || ip4.As4()[3] == 255 || ip6.As16()[15] < 10 ||
		q.Seconds < 2 || q.Seconds > 90 || q.Conflict || !q.Online || !mac(q.MAC) || len(q.Protected) == 0 || q.Occupied {
		return Plan{}, invalid
	}
	for _, s := range q.Protected {
		if !mac(s) || s == q.MAC {
			return Plan{}, invalid
		}
	}
	if (q.Mbps != 0 && !slices.Contains([]string{"upload", "download"}, q.Action)) ||
		(q.Action != "quota" && (q.Quota != 0 || q.Used != nil)) || q.Action != "schedule" && len(q.Mask) != 0 ||
		q.Action != "role" && q.Action != "isolate" && q.Role != "" || q.Action != "dns" && q.Domain != "" || q.Action != "forward" && q.Port != 0 {
		return Plan{}, invalid
	}
	p := Plan{Action: q.Action, Scope: "lab-forward-only", State: "preview"}
	limit := ""
	switch q.Action {
	case "dhcp":
		p.Scope = "dhcp-reservation"
		p.Change = fmt.Sprintf("config host\n  option mac '%s'\n  option ip '%s'", q.MAC, q.IPv4)
		return p, nil
	case "dns":
		if !regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}[.]test$`).MatchString(q.Domain) {
			return Plan{}, invalid
		}
		p.Scope = "dns-rewrite"
		p.Change = q.IPv4 + " " + q.Domain + "\n" + q.IPv6 + " " + q.Domain
		return p, nil
	case "forward":
		if q.Port < 49152 || q.Port > 65535 {
			return Plan{}, invalid
		}
		p.Scope = "lab-redirect"
		p.Change = fmt.Sprintf("config redirect\n  option src 'hltest'\n  option dest 'lab'\n  option proto 'tcp'\n  option src_ip '198.51.100.2'\n  option src_dport '%d'\n  option dest_ip '%s'\n  option dest_port '%d'\n  option target 'DNAT'", q.Port, q.IPv4, q.Port)
		return p, nil
	case "role":
		if !slices.Contains([]string{"iot", "client"}, q.Role) {
			return Plan{}, invalid
		}
		p.Scope = "explicit-role"
		p.Change = q.MAC + " -> " + q.Role
		return p, nil
	case "isolate":
		if q.Role != "iot" {
			return Plan{}, invalid
		}
		p.Scope = "lab-routed-peer-only"
	case "pause":
	case "upload", "download":
		if q.Mbps < 1 || q.Mbps > 2500 {
			return Plan{}, invalid
		}
		limit = fmt.Sprintf("limit rate over %d bytes/second burst 16 kbytes ", 125000*q.Mbps)
		p.Scope = "lab-directional-policing"
	case "quota", "schedule":
		now = now.In(time.FixedZone("Asia/Shanghai", 28800))
		key := strings.ToUpper(q.MAC)
		record := policy.DevicePolicyRecord{PolicyVersion: policy.DeviceVersion, MAC: key, Enabled: true}
		used := map[string]int64{}
		if q.Action == "quota" {
			if q.Quota < 1 || q.Quota > 1000 || q.Used == nil || *q.Used < 0 {
				return Plan{}, invalid
			}
			record.DailyQuotaGB = float64(q.Quota)
			record.QuotaAction = "block"
			used[key] = *q.Used
		} else {
			if len(q.Mask) != 7 {
				return Plan{}, invalid
			}
			for _, x := range q.Mask {
				if x >= 1<<24 {
					return Plan{}, invalid
				}
			}
			record.ScheduleEnabled = true
			record.WeeklyMask = q.Mask
		}
		plan := policy.PlanDevices(map[string]policy.DevicePolicyRecord{key: record}, policy.Topology{Immune: q.Protected}, now, used)
		p.State = plan.Status[key].State
		if p.State == "inactive" {
			return Plan{}, invalid
		}
		if !slices.Contains(plan.Blocked, key) {
			return p, nil
		}
		q.Seconds = min(q.Seconds, int(time.Unix(plan.Until[key], 0).Sub(now)/time.Second))
		if q.Seconds < 1 {
			return Plan{}, invalid
		}
	default:
		return Plan{}, invalid
	}
	raw, _ := json.Marshal(q)
	p.Table = fmt.Sprintf("hl_lab_%x", sha256.Sum256(raw))[:23]
	var b strings.Builder
	fmt.Fprintf(&b, "create table inet %s\n", p.Table)
	fmt.Fprintf(&b, "add chain inet %s leased { type filter hook forward priority -3; policy accept; }\n", p.Table)
	for _, v := range []struct{ name, typ, addr, proto, peer string }{{"v4", "ipv4_addr", q.IPv4, "ip", "198.51.100.2"}, {"v6", "ipv6_addr", q.IPv6, "ip6", "2001:db8:2::2"}} {
		fmt.Fprintf(&b, "add set inet %s %s { type %s; flags timeout; timeout %ds; }\nadd element inet %s %s { %s timeout %ds }\n", p.Table, v.name, v.typ, q.Seconds, p.Table, v.name, v.addr, q.Seconds)
		line := fmt.Sprintf("add rule inet %s leased ", p.Table)
		out := fmt.Sprintf("iifname \"hl-lan\" oifname \"hl-wan\" ether saddr %s %s saddr @%s %s daddr %s ", q.MAC, v.proto, v.name, v.proto, v.peer)
		in := fmt.Sprintf("iifname \"hl-wan\" oifname \"hl-lan\" %s saddr %s %s daddr @%s ", v.proto, v.peer, v.proto, v.name)
		if q.Action != "download" {
			b.WriteString(line + out + limit + "counter drop\n")
		}
		if q.Action == "download" || q.Action == "isolate" {
			b.WriteString(line + in + limit + "counter drop\n")
		}
	}
	p.Rules = b.String()
	return p, nil
}
