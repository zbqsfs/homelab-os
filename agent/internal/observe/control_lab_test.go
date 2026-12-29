package observe

// This file is linked only into go test. Nothing in the observer can call the
// upstream control executor. The lab uses inert strings, local temporary files
// and explicit in-memory doubles. No subprocess, kernel or live network access.
import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"homelab-agent/internal/config"
	"homelab-agent/internal/dnsrewrite"
	"homelab-agent/internal/gateway"
	"homelab-agent/internal/policy"
	"homelab-agent/internal/projection"
	"homelab-agent/internal/safeops"
)

const (
	labClient   = "02:00:00:00:50:11"
	labOperator = "02:00:00:00:50:12"
	labAP       = "02:00:00:00:50:13"
)

func TestControlLabPreview(t *testing.T) {
	p := testProfile(t)
	e := engine{profile: p}
	e.view.Devices = []projection.Device{
		{ID: "host", MAC: labClient, Status: "online", Addresses: []string{"192.0.2.113"}},
		{ID: "operator", MAC: labOperator, Addresses: p.Clients, Status: "online"},
		{ID: "gateway", Addresses: []string{p.Site.GatewayIP}},
		{ID: "conflict", MAC: labAP, Conflict: true, Status: "online", Addresses: []string{"192.0.2.112"}},
		{ID: "old", MAC: labClient, Status: "unknown"},
	}
	actions := []string{"pause", "download", "upload", "schedule", "quota", "role", "isolate", "dhcp", "dns", "forward"}
	if len(actions) != len(scopes) {
		t.Fatal("control scope changed without lab coverage")
	}
	for _, action := range actions {
		t.Run(action, func(t *testing.T) {
			for id, want := range map[string]string{"host": "observe", "operator": "protected", "gateway": "protected", "conflict": "conflict", "old": "unknown", "missing": "unknown"} {
				plan, ok := e.preview(intent{ID: id, Action: action})
				if !ok || plan["allowed"] != false || plan["reason"] != want || plan["scope"] != scopes[action] || scopes[action] == "" {
					t.Fatalf("%s: %v", id, plan)
				}
			}
		})
	}
	if _, ok := e.preview(intent{ID: "host", Action: "restart"}); ok {
		t.Fatal("unexpected domain")
	}
}

func TestControlLabPauseAndZone(t *testing.T) {
	p := testProfile(t)
	topo := policy.Topology{LAN: "br-lan", Immune: []string{labAP, labOperator}, MgmtPorts: []int{443, 8080}}
	blocked := []policy.Elem{{MAC: labClient, Timeout: 25}, {MAC: labOperator, Timeout: 25}, {MAC: labAP, Timeout: 25}}
	if got := topo.Elems(blocked, labOperator); !slices.Equal(got, []string{labClient + " timeout 25s"}) {
		t.Fatal(got)
	}
	rule := policy.BuildCtlScript(topo, policy.Ruleset{Paused: blocked, OperatorMAC: labOperator})
	for _, s := range []string{"table inet homelab_ctl", "443, 8080", "hook prerouting", "hook forward", "icmpv6 type", "ip6 daddr", "ether saddr @immune return", "67, 68, 546, 547"} {
		if !strings.Contains(rule, s) {
			t.Fatal("missing pause guard", s)
		}
	}
	if strings.Contains(rule, "flush ruleset") || strings.Contains(rule, labOperator+" timeout") {
		t.Fatal("unsafe scope")
	}
	// A role is separate from Homeport group/HA metadata. Neither AP nor
	// management client can become a target of the generated rules.
	roles := map[string]string{labClient: "iot", labAP: "iot", labOperator: "iot"}
	iot := policy.CollectIoTMACs(roles, topo)
	if !slices.Equal(iot, []string{labClient}) {
		t.Fatal(iot)
	}
	bridge := policy.BuildZBFBridgeNFT(&p.Site, true, iot)
	inet := policy.BuildZBFInetNFT(&p.Site, policy.ZBFRuleFlags{BlockIoTVPN: true, LimitIoTGateway: true}, iot)
	if !strings.Contains(bridge, "table bridge homelab_zbf_l2") || !strings.Contains(bridge, p.Site.LANSubnet) || !strings.Contains(inet, "100.64.0.0/10") {
		t.Fatal("zone scope")
	}
	// A partial apply cannot report a successful internal isolation.
	enforced := map[string]bool{}
	policy.MarkEnforcedZoneRules([]policy.ZoneFirewallRule{{ID: "l2", Enabled: true, SrcZone: "iot", DstZone: "internal", Action: "block"}}, true, false, enforced)
	if enforced["l2"] {
		t.Fatal("bridge failure was hidden")
	}
}

func TestControlLabDeviceExecutor(t *testing.T) {
	topo := policy.Topology{LAN: "br-lan", Immune: []string{labOperator, labAP}}
	now := time.Date(2026, 1, 5, 9, 40, 0, 0, time.FixedZone("Asia/Shanghai", 8*3600))
	rec := policy.DevicePolicyRecord{MAC: labClient, Enabled: true, PolicyVersion: policy.DeviceVersion, DownMbps: 16, UpMbps: 4, DailyQuotaGB: 1, QuotaAction: "block", ScheduleEnabled: true, WeeklyMask: []uint32{1 << 10, 0, 0, 0, 0, 0, 0}}
	records := map[string]policy.DevicePolicyRecord{}
	for _, mac := range []string{labOperator, labAP, labClient} {
		d := rec
		d.MAC = mac
		records[mac] = d
	}
	plan := policy.PlanDevices(records, topo, now, nil)
	if !plan.Status[labClient].QuotaUnknown || len(plan.Down) != 1 || len(plan.Up) != 1 || plan.Down[labClient] != 16 || plan.Up[labClient] != 4 {
		t.Fatal(plan)
	}
	for name, at := range map[string]time.Time{"quota-block": now, "scheduled": now.Add(time.Hour)} {
		untrusted := policy.PlanDevices(records, topo, at, map[string]int64{labClient: 1_000_000_000})
		if !slices.Equal(untrusted.Blocked, []string{labClient}) || untrusted.Status[labClient].State != name || untrusted.Until[labClient] <= at.Unix() {
			t.Fatal(name, untrusted)
		}
	}
	var commands []string
	var nft, tc string
	var foreign, failedRead bool
	run := policy.DeviceCommand(func(ctx context.Context, input, bin string, args ...string) (string, error) {
		command := bin + " " + strings.Join(args, " ")
		commands = append(commands, command)
		if strings.Contains(input, labOperator) || strings.Contains(input, labAP) {
			t.Fatal("immune identity sent to executor")
		}
		switch command {
		case "nft -f -":
			nft = input
		case "nft list table inet homelab_devices":
			if failedRead {
				return "", errors.New("readback failed")
			}
			return nft, nil
		case "tc qdisc show dev br-lan":
			if foreign {
				return "qdisc cake 1: root refcnt 2", nil
			}
			return "qdisc noqueue 0: root refcnt 2", nil
		case "tc qdisc add dev br-lan root handle 6a10: htb default 999 r2q 100":
		case "tc -batch -":
			tc = input
		case "tc filter show dev br-lan parent 6a10:":
			return tc, nil
		default:
			t.Fatalf("unexpected command %s", command)
		}
		return "", nil
	})
	prev := policy.DevicePlan{}
	got, err := policy.ApplyDevicePlan(t.Context(), run, prev, plan, records, false, false)
	must(t, err)
	if got.Down[labClient] != 16 || !strings.Contains(nft, "500000 bytes/second") || !strings.Contains(nft, "ip6 daddr") || !strings.Contains(tc, "protocol all") || !strings.Contains(tc, "dst_mac "+labClient) {
		t.Fatal("incomplete direction or IP family coverage")
	}
	failedRead = true
	if _, err := policy.ApplyDevicePlan(t.Context(), run, got, plan, records, false, false); err == nil {
		t.Fatal("failed kernel readback accepted")
	}
	foreign = true
	commands = nil
	if err := run.Download(t.Context(), plan.Down, records, false); err == nil || !slices.Equal(commands, []string{"tc qdisc show dev br-lan"}) {
		t.Fatal("foreign queue not preserved", commands)
	}
}

type labDNS struct {
	name   string
	writes int
	hosts  []byte
	reject bool
}

func (d *labDNS) WriteHosts(path string, b []byte) error {
	if path != d.name {
		return errors.New("unexpected hosts target")
	}
	d.writes++
	d.hosts = slices.Clone(b)
	return nil
}
func (d *labDNS) Reserved() []string { return []string{"reserved.example"} }
func (d *labDNS) Reload() error      { return nil }
func (d *labDNS) Verify(_ context.Context, checks []dnsrewrite.Check) error {
	if d.reject {
		d.reject = false
		return errors.New("injected DNS mismatch")
	}
	for _, c := range checks {
		if c.Want != "" && !strings.Contains(string(d.hosts), c.Want) || c.Gone != "" && strings.Contains(string(d.hosts), c.Gone) {
			return errors.New("wrong answer")
		}
	}
	return nil
}
func TestControlLabDNS(t *testing.T) {
	dir := t.TempDir()
	p := testProfile(t)
	d := &labDNS{name: filepath.Join(dir, "hosts")}
	s := &dnsrewrite.Store{Exec: d, StatePath: filepath.Join(dir, "state"), HostsPath: d.name, SiteFn: func() *config.SiteConfig { return &p.Site }, Writable: true}
	for _, name := range []string{p.Site.AllowedHosts[0], "reserved.example"} {
		if _, err := s.Change(t.Context(), dnsrewrite.DNSRewrite{Domain: name, A: "192.0.2.88"}, false, instant); !errors.Is(err, dnsrewrite.ErrProtected) || d.writes != 0 {
			t.Fatalf("protected DNS %s", name)
		}
	}
	first := dnsrewrite.DNSRewrite{Domain: "service.example", A: "192.0.2.18", AAAA: "2001:db8::18"}
	_, err := s.Change(t.Context(), first, false, instant)
	must(t, err)
	d.reject = true
	second := first
	second.A = "192.0.2.19"
	second.AAAA = "2001:db8::19"
	if _, err := s.Change(t.Context(), second, false, instant); !errors.Is(err, dnsrewrite.ErrRolledBack) {
		t.Fatal(err)
	}
	entries, pending, err := s.View()
	must(t, err)
	if pending || len(entries) != 1 || entries[0].A != first.A || entries[0].AAAA != first.AAAA || d.writes != 3 {
		t.Fatal("DNS transaction not restored")
	}
}

func TestControlLabFileTransactions(t *testing.T) {
	dhcp := gateway.DHCPLedger{Sources: map[string]bool{"config": true, "leases": true, "neighbors": true}, Entries: []gateway.LedgerAddress{{IP: "192.0.2.120", MAC: labClient}}}
	if code, _ := dhcp.CheckPin("192.0.2.120", labAP); code != 409 {
		t.Fatal("duplicate lease")
	}
	dhcp.Sources["neighbors"] = false
	if code, _ := dhcp.CheckPin("192.0.2.122", labClient); code != 503 {
		t.Fatal("partial lease inventory")
	}
	for _, scenario := range []string{"timeout", "reboot", "drift", "confirmed", "journal-error", "watchdog-error"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			paths := map[string]string{"dhcp": filepath.Join(dir, "leases"), "firewall": filepath.Join(dir, "forwards")}
			for _, p := range paths {
				must(t, os.WriteFile(p, []byte("baseline"), 0600))
			}
			now := time.Minute
			reloads := 0
			open := func(boot string) *safeops.Store {
				return &safeops.Store{Dir: filepath.Join(dir, "journal"), Boot: boot, Config: paths, Elapsed: func() time.Duration { return now }, Restore: func(s safeops.Service) error {
					reloads++
					b, e := os.ReadFile(paths[s.Name])
					if e != nil || string(b) != "baseline" {
						t.Fatal("must restore original before reload")
					}
					if scenario == "watchdog-error" {
						return errors.New("simulated reload failed")
					}
					return nil
				}}
			}
			s := open("one")
			service := safeops.Service{Name: "firewall", Active: true}
			if scenario == "journal-error" {
				must(t, os.WriteFile(s.Dir, []byte("unavailable"), 0600))
			}
			before := []byte("baseline")
			id, err := s.Apply(service, before, []byte("candidate"))
			read := func(want string) {
				t.Helper()
				b, e := os.ReadFile(paths["firewall"])
				must(t, e)
				if string(b) != want {
					t.Fatalf("unexpected config %q", b)
				}
			}
			if scenario == "journal-error" {
				if err == nil {
					t.Fatal("wrote without journal")
				}
				read("baseline")
				return
			}
			must(t, err)
			read("candidate")
			if !errors.Is(s.Confirm(id), safeops.ErrStale) {
				t.Fatal("confirmed without readback")
			}
			if _, e := open("one").Apply(safeops.Service{Name: "dhcp"}, before, []byte("other")); !errors.Is(e, safeops.ErrBusy) {
				t.Fatal("pending operation not exclusive")
			}
			must(t, s.Ready(id))
			boot := "one"
			switch scenario {
			case "reboot":
				boot = "two"
			case "drift":
				must(t, os.WriteFile(paths["firewall"], []byte("external"), 0600))
			case "confirmed":
				must(t, s.Confirm(id))
			}
			if scenario != "reboot" {
				now += safeops.Window
			}
			watchdog := open(boot)
			err = watchdog.Recover("")
			switch scenario {
			case "drift":
				if !errors.Is(err, safeops.ErrDrift) || !watchdog.HasPending() || reloads != 0 {
					t.Fatal("third party edit not protected")
				}
				read("external")
			case "confirmed":
				must(t, err)
				if watchdog.HasPending() || reloads != 0 {
					t.Fatal("confirmed state restored")
				}
				read("candidate")
			case "watchdog-error":
				if err == nil || !watchdog.HasPending() || reloads != 1 {
					t.Fatal("lost failed restore")
				}
				read("baseline")
				if !errors.Is(open(boot).Recover(""), safeops.ErrBusy) || reloads != 1 {
					t.Fatal("missing retry backoff")
				}
			default:
				must(t, err)
				if watchdog.HasPending() || reloads != 1 {
					t.Fatal("unconfirmed state not restored")
				}
				read("baseline")
			}
		})
	}
}
