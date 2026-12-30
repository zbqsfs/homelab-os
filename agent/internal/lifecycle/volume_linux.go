// Package lifecycle checks storage and resource prerequisites without changing
// the host. Image transactions in this package are restricted to offline roots.
package lifecycle

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const cgroup = "/sys/fs/cgroup/"

// CheckControllers reports availability, never enabling controllers globally.
func CheckControllers() error {
	return checkControllers(os.ReadFile)
}
func checkControllers(read func(string) ([]byte, error)) error {
	for _, file := range []string{"cgroup.controllers", "cgroup.subtree_control"} {
		raw, err := read(cgroup + file)
		if err != nil {
			return err
		}
		for _, key := range []string{"cpu", "memory", "pids"} {
			if !slices.Contains(strings.Fields(string(raw)), key) {
				return fmt.Errorf("%s: %s controller unavailable", file, key)
			}
		}
	}
	return nil
}

// CheckVolume verifies that dataDir is on the intended writable, executable,
// local data volume. A directory on the router's system partition never counts.
func CheckVolume(dataDir, mount, device string, minBytes uint64) error {
	if !cleanAbsolute(dataDir) || !cleanAbsolute(mount) || !strings.HasPrefix(dataDir, mount+"/") {
		return errors.New("expected a dedicated mount and child data directory")
	}
	if mount == "/"+volume {
		if os.Geteuid() != 0 {
			return errors.New("root required for household volume")
		}
		if err := checkHouseholdLayout(mount, device); err != nil {
			return err
		}
	}
	for _, p := range []string{mount, dataDir} {
		fi, err := os.Lstat(p)
		real, resolveErr := filepath.EvalSymlinks(p)
		if err != nil || resolveErr != nil || !fi.IsDir() || real != p {
			return errors.New("missing or symlinked storage path")
		}
	}
	if !cleanAbsolute(device) || !strings.HasPrefix(device, "/dev/") {
		return errors.New("expected a block device under /dev")
	}
	var dev, dir, base unix.Stat_t
	if unix.Stat(device, &dev) != nil || dev.Mode&unix.S_IFMT != unix.S_IFBLK ||
		unix.Stat(dataDir, &dir) != nil || dir.Dev != dev.Rdev ||
		unix.Stat("/", &base) != nil || base.Dev == dir.Dev {
		return errors.New("mounted device identity mismatch or system partition")
	}
	raw, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	identity := fmt.Sprintf("%d:%d", unix.Major(dev.Rdev), unix.Minor(dev.Rdev))
	if err := checkMount(string(raw), mount, dataDir, identity); err != nil {
		return err
	}
	var st unix.Statfs_t
	if err := unix.Statfs(dataDir, &st); err != nil {
		return err
	}
	if st.Flags&(unix.ST_RDONLY|unix.ST_NOEXEC) != 0 || unix.Access(dataDir, unix.W_OK|unix.X_OK) != nil {
		return errors.New("data mount is read-only, noexec or inaccessible")
	}
	return checkSpace(st.Bavail*uint64(st.Bsize), st.Ffree, minBytes)
}

func trustedVolume(info os.FileInfo) bool {
	return info.IsDir() && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid()) && info.Mode().Perm()&0022 == 0
}

// The initial preflight, live plan and observer must agree on the layout.
// No placeholder UUID or fallback device name is valid on the live volume.
func checkHouseholdLayout(mount, device string) error {
	if !byUUID.MatchString(device) {
		return errors.New("reviewed /dev/disk/by-uuid/<UUID> required")
	}
	info, err := os.Lstat(mount)
	if err != nil || !trustedVolume(info) {
		return errors.New("missing or untrusted household mount directory")
	}
	if err := privateDir(filepath.Join(mount, "apps")); err != nil {
		return fmt.Errorf("household apps: %w", err)
	}
	return nil
}

func cleanAbsolute(s string) bool {
	return filepath.IsAbs(s) && filepath.Clean(s) == s && s != "/" && !strings.ContainsAny(s, " \t\r\n\\")
}

func checkSpace(free, inodes, minBytes uint64) error {
	if free < minBytes || inodes < 128 {
		return errors.New("insufficient free bytes or inodes")
	}
	return nil
}

// Match the trial monitor's reserve before installation. Withdrawal still
// uses the smaller absolute minimum to allow cleanup on a nearly full disk.
func checkTrialReserve(available, blocks uint64) error {
	if blocks == 0 || available > blocks {
		return errors.New("invalid household volume counters")
	}
	if 100*float64(available)/float64(blocks) < 20 {
		return errors.New("household volume below 20 percent free")
	}
	return nil
}

func checkMount(table, mount, dataDir, deviceID string) error {
	found := false
	for line := range strings.SplitSeq(table, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		point := fields[4]
		if point == "/overlay" && fields[2] == deviceID {
			return errors.New("system overlay device")
		}
		if point != mount {
			if mount == "/"+volume && (point == "/"+ledger || strings.HasPrefix(point, "/"+ledger+"/")) {
				return errors.New("nested lifecycle mount")
			}
			if strings.HasPrefix(point, dataDir+"/") || (strings.HasPrefix(point, mount+"/") && (point == dataDir || strings.HasPrefix(dataDir, point+"/"))) {
				return errors.New("nested mount under or above data directory")
			}
			continue
		}
		sep := slices.Index(fields, "-")
		if found || fields[2] != deviceID || fields[3] != "/" || sep < 6 || sep+3 >= len(fields) ||
			!slices.Contains([]string{"ext4", "xfs", "btrfs"}, fields[sep+1]) {
			return errors.New("unexpected, stacked or non-local mount")
		}
		if mount == "/"+volume && fields[sep+1] != "ext4" {
			return errors.New("household volume requires ext4")
		}
		opts := strings.Split(fields[5]+","+fields[sep+3], ",")
		if !slices.Contains(opts, "rw") || slices.Contains(opts, "ro") || slices.Contains(opts, "noexec") {
			return errors.New("data mount must be rw,exec")
		}
		found = true
	}
	if !found {
		return errors.New("dedicated mount absent")
	}
	return nil
}
