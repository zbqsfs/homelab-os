package main

import (
	"fmt"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func secure() {
	need(os.Getegid() == 0, "root-group")
	unix.Umask(0077)
	need(unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{}) == nil && unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0) == nil, "process-security")
}
func renameFresh(from, to string) {
	need(unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE) == nil, "no-overwrite")
}
func lockApps() *os.File {
	folder(vol+"/apps", true)
	f, err := os.Open(vol + "/apps")
	need(err == nil && unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) == nil, "suite-busy")
	return f
}
func mountGuard(device string) uint64 {
	folder(vol, false)
	folder(vol+"/apps", true)
	folder("/etc/init.d", false)
	folder("/etc/rc.d", false)
	need(devRE.MatchString(device) && !absent("/sbin/procd") && !absent("/etc/openwrt_release"), "host")
	need(trusted(device).Mode()&os.ModeSymlink != 0, "required-device-link")
	path, err := filepath.EvalSymlinks(device)
	need(err == nil && filepath.Dir(path) == "/dev", "device-path")
	var src, dst, root unix.Stat_t
	need(unix.Stat(device, &src) == nil && src.Mode&unix.S_IFMT == unix.S_IFBLK && unix.Stat(vol, &dst) == nil && unix.Stat("/", &root) == nil && src.Rdev == dst.Dev && dst.Dev != root.Dev, "volume-device")
	expect := fmt.Sprintf("%d:%d", unix.Major(src.Rdev), unix.Minor(src.Rdev))
	matches := 0
	for _, line := range strings.Split(text("/proc/self/mountinfo"), "\n") {
		fields := strings.Fields(line)
		need(len(fields) > 6, "mountinfo")
		m := fields[4]
		need(!strings.HasPrefix(m, vol+"/") && !strings.HasPrefix(m, inbox+"/") && m != inbox && !strings.HasPrefix(m, "/etc/init.d/") && !strings.HasPrefix(m, "/etc/rc.d/"), "nested-mount")
		if m == vol || fields[2] == expect {
			flags := strings.Split(fields[5], ",")
			need(m == vol && fields[2] == expect && fields[3] == "/" && strings.Contains(line, " - ext4 ") && slices.Contains(flags, "rw") && !slices.Contains(flags, "noexec") && slices.Contains(flags, "nodev") && slices.Contains(flags, "nosuid"), "mount-options")
			matches++
		}
	}
	need(matches == 1, "mount-count")
	need(trusted("/tmp").Mode() == os.ModeDir|os.ModeSticky|0777, "temporary-permissions")
	var st unix.Statfs_t
	need(unix.Statfs("/tmp", &st) == nil && st.Type == unix.TMPFS_MAGIC, "temporary-volume")
	for _, f := range []string{"cgroup.controllers", "cgroup.subtree_control"} {
		available := strings.Fields(text("/sys/fs/cgroup/" + f))
		for _, k := range []string{"cpu", "memory", "pids"} {
			need(slices.Contains(available, k), "controllers")
		}
	}
	return src.Rdev
}
