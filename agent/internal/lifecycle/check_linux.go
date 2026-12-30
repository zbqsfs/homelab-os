package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

type Report struct {
	BootRegistered bool     `json:"bootRegistered"`
	PlanDigest     string   `json:"planDigest,omitempty"`
	TargetPhase    string   `json:"targetPhase,omitempty"`
	TargetRelease  string   `json:"targetRelease,omitempty"`
	Scope          string   `json:"scope"`
	Phase          string   `json:"phase,omitempty"`
	Release        string   `json:"release,omitempty"`
	Revision       string   `json:"revision,omitempty"`
	Device         string   `json:"device,omitempty"`
	FreeBytes      uint64   `json:"freeBytes"`
	FreeInodes     uint64   `json:"freeInodes"`
	Dependencies   []string `json:"dependencies"`
	Listeners      []int    `json:"listeners,omitempty"`
	ExistingRules  []string `json:"existingRules,omitempty"`
	Changes        []string `json:"changes,omitempty"`
	Retained       []string `json:"retained,omitempty"`
	Blockers       []string `json:"blockers,omitempty"`
	Pending        bool     `json:"pending"`
	HistoryHash    string   `json:"historyHash,omitempty"`
}

func (r *Report) block(err error) {
	if err != nil {
		r.Blockers = append(r.Blockers, err.Error())
	}
}

func (r *Report) check() error {
	if len(r.Blockers) > 0 {
		return errors.New("blocked, see blockers")
	}
	return nil
}

// PreflightLive deliberately exposes no mutation action. Read-only commands
// are fixed and run without a shell; raw firewall data stays on the host.
func PreflightLive(device string) (Report, error) { return hostChecks(device, false, false) }
func hostChecks(device string, manual, teardown bool) (Report, error) {
	return inspectHost(device, manual, teardown, "")
}
func inspectHost(device string, manual, teardown bool, operation string) (Report, error) {
	boot := operation == "register" || operation == "unregister" || operation == "verify"
	r := Report{Scope: "linux/amd64 host inspection only", Device: device,
		Dependencies: []string{"root", "procd", "nginx TLS vhost + password", "nft", "tc inventory", "cgroup v2 cpu memory pids", "dedicated ext4 rw,exec volume by UUID", "reviewed offline release"},
		Changes:      []string{"proposed: /" + app, "proposed: /" + ledger},
	}
	if manual {
		r.Scope = "manual observer on dedicated volume; stopped files only"
		r.Changes = nil
	}
	if runtime.GOARCH != "amd64" || os.Geteuid() != 0 {
		r.block(errors.New("linux/amd64 root required for host checks"))
	}
	for _, p := range []string{"/etc/openwrt_release", "/sbin/procd", "/etc/rc.common", "/usr/sbin/nginx", "/usr/sbin/nft"} {
		_, err := os.Stat(p)
		r.block(err)
	}
	// apps must exist in a reviewed layout. The observer subdirectory may
	// legitimately not exist yet; it must not be created by a read-only plan.
	probe := "/" + volume + "/apps"
	reserve := uint64(minSpace)
	if teardown {
		reserve = 8 << 20
	} else {
		r.block(CheckControllers())
	}
	var st unix.Statfs_t
	if err := CheckVolume(probe, "/"+volume, device, reserve); err != nil {
		r.block(err)
	} else if err := unix.Statfs("/"+volume, &st); err != nil {
		r.block(err)
	} else {
		r.FreeBytes = st.Bavail * uint64(st.Bsize)
		r.FreeInodes = st.Ffree
		if !teardown {
			r.block(checkTrialReserve(st.Bavail, st.Blocks))
		}
	}
	forbidden := []string{"/etc/homelab-safeops/pending.json", "/etc/init.d/homelab-agent", "/etc/init.d/homelab-guardian", "/" + initFile, "/" + keepFile, "/" + startLink, "/" + stopLink}
	if manual {
		forbidden = append(forbidden, "/"+app+"/nikki-mixin.pending-rollback.yaml", "/"+history+"-wal", "/"+history+"-shm", "/"+history+"-journal")
		if _, err := os.Lstat(cgroup + "homelab-observe"); !os.IsNotExist(err) {
			r.block(checkIdleGroup(cgroup+"homelab-observe", !teardown))
		}
	} else {
		forbidden = append(forbidden, "/"+app, "/"+ledger, "/"+purgeIntent, cgroup+"homelab-observe")
	}
	for _, p := range forbidden {
		if operation == "unregister" && strings.HasPrefix(p, "/"+history+"-") {
			continue
		}
		if boot && manual && (p == "/"+initFile || p == "/"+startLink || p == "/"+stopLink) {
			continue
		}
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			r.block(fmt.Errorf("review existing or inaccessible %s", p))
		}
	}
	for _, p := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		b, err := os.ReadFile(p)
		r.block(err)
		if err == nil {
			r.Listeners = append(r.Listeners, tcpPorts(string(b))...)
		}
	}
	if slices.Contains(r.Listeners, 4180) || slices.Contains(r.Listeners, 4443) {
		r.block(errors.New("review occupied agent or rescue port"))
	}
	if os.Geteuid() == 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		b, err := exec.CommandContext(ctx, "/usr/sbin/nft", "list", "tables").Output()
		if err != nil {
			r.block(errors.New("cannot inventory firewall tables"))
		} else {
			for _, t := range []string{"homelab_zbf", "homelab_zbf_l2", "homelab_ctl", "homelab_devices"} {
				if slices.Contains(strings.Fields(string(b)), t) {
					r.ExistingRules = append(r.ExistingRules, t)
				}
			}
		}
		q, err := exec.CommandContext(ctx, "/sbin/tc", "qdisc", "show", "dev", "br-lan").Output()
		if err != nil {
			r.Retained = append(r.Retained, "qdisc unknown; control locked")
		}
		if strings.Contains(string(q), "6a10:") {
			r.ExistingRules = append(r.ExistingRules, "br-lan 6a10:")
		}
	}
	if len(r.ExistingRules) > 0 {
		r.block(errors.New("review pre-existing project rules"))
	}
	return r, r.check()
}

func tcpPorts(s string) []int {
	ports := []int{}
	for line := range strings.SplitSeq(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || f[3] != "0A" {
			continue
		}
		_, port, _ := strings.Cut(f[1], ":")
		n, err := strconv.ParseUint(port, 16, 16)
		if err == nil {
			ports = append(ports, int(n))
		}
	}
	return ports
}

const marker = ".hlctl-offline.json"

type inventory struct {
	Version     int
	Offline     bool
	Device      string
	Writable    bool
	Executable  bool
	Mounted     bool
	FreeBytes   uint64
	FreeInodes  uint64
	Controllers []string
	Delegated   []string
	Listeners   []int
	Rules       []string
	Idle        bool
}

func imageChecks(r *os.Root, result *Report, op string) error {
	result.Dependencies = []string{"offline exclusive image", "dedicated volume", "procd", "cgroup v2 cpu memory pids", "authentication", "out-of-band release hash"}
	e, b, err := inspect(r, marker, 4096)
	var inv inventory
	if err != nil || e.UID != uint32(os.Geteuid()) || e.Mode != 0600 || json.Unmarshal(b, &inv) != nil || inv.Version != 1 || !inv.Offline || !cleanAbsolute(inv.Device) || !strings.HasPrefix(inv.Device, "/dev/") {
		return errors.New("missing private offline inventory v1")
	}
	result.Device = inv.Device
	result.FreeBytes = inv.FreeBytes
	result.FreeInodes = inv.FreeInodes
	var st unix.Statfs_t
	if err := unix.Statfs(r.Name(), &st); err != nil {
		return err
	}
	result.FreeBytes = min(result.FreeBytes, st.Bavail*uint64(st.Bsize))
	result.FreeInodes = min(result.FreeInodes, st.Ffree)
	result.Listeners = inv.Listeners
	result.ExistingRules = inv.Rules
	if !inv.Mounted || !inv.Writable || !inv.Executable {
		result.block(errors.New("unavailable image volume"))
	}
	if !inv.Idle || inv.Listeners == nil || inv.Rules == nil || len(inv.Rules) > 0 ||
		slices.Contains(inv.Listeners, 4180) || slices.Contains(inv.Listeners, 4443) {
		result.block(errors.New("image is busy or network inventory not clean"))
	}
	for _, p := range []string{"etc/homelab-safeops/pending.json", "etc/init.d/homelab-agent", "etc/init.d/homelab-guardian", app + "/nikki-mixin.pending-rollback.yaml", app + "/history.db-wal", app + "/history.db-shm", app + "/history.db-journal"} {
		if op == "unregister" && strings.HasPrefix(p, history+"-") {
			continue
		}
		if _, err := r.Lstat(p); !os.IsNotExist(err) {
			result.block(fmt.Errorf("unresolved recovery or database sidecar %s", p))
		}
	}
	for _, d := range []string{volume + "/apps", "etc/init.d", "etc/rc.d", "lib/upgrade/keep.d"} {
		f, err := r.Lstat(d)
		if err != nil || !f.IsDir() || checkPath(r, d) != nil {
			result.block(fmt.Errorf("missing image directory %s", d))
		}
	}
	if !slices.Contains([]string{"audit", "disable", "uninstall", "purge", "recover", "unregister"}, op) {
		result.block(checkSpace(result.FreeBytes, result.FreeInodes, minSpace))
		result.block(checkControllers(func(path string) ([]byte, error) {
			c := inv.Controllers
			if strings.HasSuffix(path, "subtree_control") {
				c = inv.Delegated
			}
			return []byte(strings.Join(c, " ")), nil
		}))
	}
	return result.check()
}
