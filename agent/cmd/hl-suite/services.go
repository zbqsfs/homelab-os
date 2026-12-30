package main

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

var mainLinks = []string{"/etc/rc.d/S95homelab-observe", "/etc/rc.d/K10homelab-observe"}
var auxLinks = []string{"/etc/rc.d/S96homelab-collect", "/etc/rc.d/K09homelab-collect"}

func verifyLink(p, name string) {
	info := trusted(p)
	target, err := os.Readlink(p)
	need(info.Mode()&os.ModeSymlink != 0 && err == nil && target == "../init.d/"+name, "boot-link")
}
func bootCheck() {
	for _, n := range names("/etc/rc.d") {
		p := "/etc/rc.d/" + n
		if slices.Contains(mainLinks, p) || slices.Contains(auxLinks, p) {
			continue
		}
		dest, _ := os.Readlink(p)
		for _, name := range []string{"homelab-collect", "homelab-observe", "hl-mihomo-read", "hl-ha-read", "hl-inputs"} {
			need(!strings.HasSuffix(n, name) && filepath.Base(dest) != name, "boot-alias")
		}
	}
	for _, n := range []string{"hl-mihomo-read", "hl-ha-read", "hl-inputs"} {
		need(absent("/etc/init.d/"+n), "legacy-boot")
	}
}
func (e *Engine) registered(s State) bool {
	on := !absent(active)
	if on {
		need(s.Phase == "installed", "registration-phase")
		var rec struct {
			Version                   int
			Device, Revision, Release string
		}
		decoded(read(active, 0600, 65536), &rec)
		need(rec.Version == 1 && rec.Device == e.args.Device && rec.Revision == s.Revision && rec.Release == s.Release, "boot-receipt")
		r := e.revision(s)
		src := strings.NewReplacer("@OBSERVER_UUID@", filepath.Base(e.args.Device), "@OBSERVER_SHA256@", r.Assets["homelab-observe"]).Replace(r.Template)
		need(checksum(core, 0700) == sum([]byte(src)), "observer-init")
		for _, p := range mainLinks {
			verifyLink(p, "homelab-observe")
		}
	} else {
		need(absent(core), "unexpected-core-init")
		for _, p := range mainLinks {
			need(absent(p), "unexpected-core-link")
		}
	}
	return on
}
func (e *Engine) auxStatus() int {
	n := 0
	if !absent(collector) {
		need(e.allowedCode("startup/homelab-collect", checksum(collector, 0700)), "collector-init")
		n++
	}
	for _, p := range auxLinks {
		if !absent(p) {
			verifyLink(p, "homelab-collect")
			n++
		}
	}
	return n
}
func (e *Engine) auxiliary(enable bool) {
	e.auxStatus()
	if enable {
		if absent(collector) {
			create(collector, e.file("startup/homelab-collect"), 0700)
		}
		for _, p := range auxLinks {
			if absent(p) {
				need(os.Symlink("../init.d/homelab-collect", p) == nil, "link")
				syncDir("/etc/rc.d")
			}
		}
		need(e.auxStatus() == 3, "incomplete-collector")
	} else {
		for _, p := range auxLinks {
			if !absent(p) {
				verifyLink(p, "homelab-collect")
				need(os.Remove(p) == nil, "unlink")
				syncDir("/etc/rc.d")
			}
		}
		if !absent(collector) {
			h := checksum(collector, 0700)
			need(e.allowedCode("startup/homelab-collect", h), "collector-drift")
			removeKnown(collector, h, 0700)
		}
		need(e.auxStatus() == 0, "collector-residue")
	}
}
func findApp(name string) string {
	for _, d := range []string{"/bin/", "/usr/bin/", "/sbin/", "/usr/sbin/"} {
		if !absent(d + name) {
			return d + name
		}
	}
	panic(fault("missing-" + name))
}

type processes map[string]int

var executables = map[string]string{"mihomo": "hl-mihomo-read", "inputs": "hl-inputs", "ha": "hl-ha-read"}

func serviceStatus(name string, verify bool) processes {
	b := run("procd-read", findApp("ubus"), "call", "service", "list", string(encoded(map[string]string{"name": name})))
	return servicePIDs(name, b, verify)
}
func servicePIDs(name string, b []byte, verify bool) processes {
	var services map[string]struct {
		Instances map[string]struct {
			Running bool
			PID     int
		}
	}
	decoded(b, &services)
	found := processes{}
	seen := map[int]bool{}
	for key, inst := range services[name].Instances {
		if !inst.Running {
			continue
		}
		path := app + "/homelab-observe"
		if name == "homelab-collect" {
			n, ok := executables[key]
			need(ok, "unapproved-reader")
			path = reader(n)
		} else {
			need(name == "homelab-observe" && len(found) == 0, "unknown-instance")
			key = "observer"
		}
		id := inst.PID
		need(id > 1 && !seen[id], "ambiguous-instance")
		seen[id] = true
		if verify {
			p := "/proc/" + strconv.Itoa(id)
			exe, err := os.Readlink(p + "/exe")
			need(err == nil && exe == path, "instance-path")
			if key == "observer" {
				need(text(p+"/cgroup") == "0::/homelab-observe", "observer-cgroup")
			}
		}
		found[key] = id
	}
	return found
}
func noExtraReaders(want processes) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	for role, name := range executables {
		cmd := exec.CommandContext(ctx, findApp("pidof"), name)
		b, err := cmd.Output()
		if err != nil {
			e, ok := err.(*exec.ExitError)
			need(ok && e.ExitCode() == 1 && len(b) == 0 && len(e.Stderr) == 0, "reader-status")
			if want[role] != 0 {
				return false
			}
		} else if want[role] < 2 || trim(b) != strconv.Itoa(want[role]) {
			return false
		}
	}
	return true
}
func (p processes) matches(want []string) bool {
	if len(p) != len(want) {
		return false
	}
	for _, key := range want {
		if p[key] < 2 {
			return false
		}
	}
	return true
}
func (p processes) exited() bool {
	for _, id := range p {
		if !absent("/proc/" + strconv.Itoa(id)) {
			return false
		}
	}
	return true
}
func observerIdle() bool {
	const group = "/sys/fs/cgroup/homelab-observe"
	if observerListener() {
		return false
	}
	if !absent(group) && (text(group+"/cgroup.procs") != "" || !slices.Contains(strings.Split(text(group+"/cgroup.events"), "\n"), "populated 0")) {
		return false
	}
	for _, s := range []string{"-shm", "-wal", "-journal"} {
		if !absent(app + "/history.db" + s) {
			return false
		}
	}
	return true
}

// procd may publish a PID before exec and before the observer has joined its cgroup.
// Wait for its own startup signal before checking the process path and cgroup.
func waitStarted(name string, roles []string) {
	for i := 0; i < 50; i++ {
		p := serviceStatus(name, false)
		if p.matches(roles) && ((name == "homelab-observe" && observerListener()) || (name == "homelab-collect" && noExtraReaders(p))) {
			need(maps.Equal(p, serviceStatus(name, true)), "instance-replaced")
			return
		}
		time.Sleep(time.Second / 2)
	}
	need(false, "start-timeout-"+name)
}
func waitStopped(name string, p processes) {
	for i := 0; i < 50; i++ {
		if len(serviceStatus(name, false)) == 0 && p.exited() {
			if (name == "homelab-observe" && observerIdle()) || (name == "homelab-collect" && noExtraReaders(nil)) {
				return
			}
		}
		time.Sleep(time.Second / 2)
	}
	need(false, "stop-timeout-"+name)
}
func observerListener() bool {
	count := 0
	for _, file := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		for _, l := range strings.Split(text(file), "\n") {
			row := strings.Fields(l)
			if len(row) >= 4 && row[3] == "0A" {
				need(!strings.HasSuffix(row[1], ":115B"), "occupied-rescue-port")
			}
			if len(row) < 4 || row[3] != "0A" || !strings.HasSuffix(row[1], ":1054") {
				continue
			}
			need(row[1] == "0100007F:1054", "public-listener")
			count++
		}
	}
	need(count <= 1, "multiple-listeners")
	return count == 1
}
func (e *Engine) quiesce(s State) {
	old := serviceStatus("homelab-collect", true)
	if len(old) > 0 {
		need(e.auxStatus() == 3 && noExtraReaders(old), "unowned-collector")
		run("stop-collector", collector, "stop")
	}
	waitStopped("homelab-collect", old)
	checkInbox(nil)
	old = serviceStatus("homelab-observe", true)
	if len(old) > 0 {
		need(e.registered(s), "unowned-observer")
		run("stop-observer", core, "stop")
	}
	waitStopped("homelab-observe", old)
}
func (e *Engine) health() {
	p := serviceStatus("homelab-collect", true)
	need(len(e.wanted) > 0 && p.matches(e.wanted) && noExtraReaders(p) && !absent(inbox), "collector-not-running")
	need(serviceStatus("homelab-observe", true)["observer"] > 1 && observerListener(), "service-health")
}
func (e *Engine) launch() {
	need(e.registered(e.state()) && e.auxStatus() == 3, "service-pair")
	checkInbox(nil)
	run("start-observer", core, "start")
	waitStarted("homelab-observe", []string{"observer"})
	run("start-collector", collector, "start")
	waitStarted("homelab-collect", e.wanted)
	time.Sleep(2 * time.Second)
	e.health()
}
