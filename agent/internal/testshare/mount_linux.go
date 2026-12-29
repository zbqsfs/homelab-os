// Package testshare implements a small, offline-admin file tool for an
// explicitly marked scratch directory. It is never linked into the web API.
package testshare

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

var (
	ErrMount     = errors.New("expected an existing, dedicated, verified test mount")
	ErrUnsafe    = errors.New("unsafe entry, ownership, permissions or sharing semantics")
	ErrLimit     = errors.New("scratch share size or entry limit exceeded")
	ErrBusy      = errors.New("test directory or file is busy or locking unavailable")
	ErrChanged   = errors.New("target or directory changed; inspect before retrying")
	ErrExists    = errors.New("name in use, including case variants")
	ErrArguments = errors.New("invalid or missing operation arguments")
	ErrPublish   = errors.New("atomic publication unavailable or sync uncertain; inspect before retrying")
	uuidPath     = regexp.MustCompile(`^/dev/disk/by-uuid/[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$`)
	smbPath      = regexp.MustCompile(`^//[A-Za-z0-9][A-Za-z0-9.-]*/[A-Za-z0-9][A-Za-z0-9._-]*$`)
	directory    = regexp.MustCompile(`^hl-test-[a-z0-9][a-z0-9_-]{0,39}$`)
)

const marker = ".hl-share-v1"

type Location struct {
	Mount  string `json:"mount"`
	Device string `json:"device"`
	Dir    string `json:"directory"`
}

func (l Location) valid() bool {
	return directory.MatchString(l.Dir) &&
		(uuidPath.MatchString(l.Device) || smbPath.MatchString(l.Device)) &&
		(strings.HasPrefix(l.Mount, "/mnt/") || strings.HasPrefix(l.Mount, "/media/")) &&
		filepath.Clean(l.Mount) == l.Mount && !strings.ContainsAny(l.Mount, "\t\r\n \\") &&
		l.Mount != "/mnt/hl-data" && !strings.HasPrefix(l.Mount, "/mnt/hl-data/")
}

func (l Location) checkTable(raw, dev string) error {
	if !l.valid() {
		return ErrMount
	}
	matched := false
	for line := range strings.SplitSeq(raw, "\n") {
		f := strings.Fields(line)
		if len(f) < 6 {
			continue
		}
		if strings.HasPrefix(f[4], l.Mount+"/") {
			return ErrMount
		}
		if f[4] != l.Mount {
			continue
		}
		sep := slices.Index(f, "-")
		if matched || f[2] != dev || f[3] != "/" || sep < 6 || sep+3 >= len(f) {
			return ErrMount
		}
		opts := strings.Split(f[5]+","+f[sep+3], ",")
		if !slices.Contains(opts, "rw") || slices.Contains(opts, "ro") {
			return ErrMount
		}
		if smbPath.MatchString(l.Device) {
			if f[sep+1] != "cifs" || f[sep+2] != l.Device {
				return ErrMount
			}
			for _, unsafe := range []string{"nobrl", "noperm", "noserverino", "cache=loose"} {
				if slices.Contains(opts, unsafe) {
					return ErrMount
				}
			}
		} else if !slices.Contains([]string{"ext4", "xfs", "btrfs"}, f[sep+1]) {
			return ErrMount
		}
		matched = true
	}
	if !matched {
		return ErrMount
	}
	return nil
}

func (l Location) verifyMount(dirfd int) error {
	real, err := filepath.EvalSymlinks(l.Mount)
	if err != nil || real != l.Mount {
		return ErrMount
	}
	var st, root, current unix.Stat_t
	if unix.Fstat(dirfd, &st) != nil || unix.Stat(l.Mount, &current) != nil || !sameInode(st, current) ||
		unix.Stat("/", &root) != nil || st.Dev == root.Dev {
		return ErrMount
	}
	for _, other := range []string{"/overlay", "/mnt/hl-data"} {
		if unix.Stat(other, &root) == nil && st.Dev == root.Dev {
			return ErrMount
		}
	}
	if uuidPath.MatchString(l.Device) {
		var block unix.Stat_t
		if unix.Stat(l.Device, &block) != nil || block.Mode&unix.S_IFMT != unix.S_IFBLK || st.Dev != block.Rdev {
			return ErrMount
		}
	}
	raw, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return ErrMount
	}
	return l.checkTable(string(raw), fmt.Sprintf("%d:%d", unix.Major(st.Dev), unix.Minor(st.Dev)))
}

func sameInode(a, b unix.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino
}
func sameVersion(a, b unix.Stat_t) bool {
	return sameInode(a, b) && a.Ctim == b.Ctim && a.Mtim == b.Mtim && a.Size == b.Size &&
		a.Mode == b.Mode && a.Nlink == b.Nlink && a.Uid == b.Uid && a.Gid == b.Gid
}
func owned(st unix.Stat_t) bool {
	return st.Mode == unix.S_IFREG|0600 && st.Nlink == 1 && st.Uid == uint32(os.Geteuid())
}

// A single leaf relative to an open directory. No software fallback for
// kernels without the required mount and symlink resolution guarantees.
func openAt(fd int, name string, flags int, mode uint64) (int, error) {
	return unix.Openat2(fd, name, &unix.OpenHow{
		Flags: uint64(flags | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK), Mode: mode,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
}
func regular(fd int, name string, flags int) (*os.File, unix.Stat_t, error) {
	var initial, st unix.Stat_t
	if unix.Fstatat(fd, name, &initial, unix.AT_SYMLINK_NOFOLLOW) != nil || !owned(initial) {
		return nil, st, ErrUnsafe
	}
	file, err := openAt(fd, name, flags, 0)
	if err != nil {
		return nil, st, ErrUnsafe
	}
	if unix.Fstat(file, &st) != nil || !sameVersion(initial, st) {
		unix.Close(file)
		return nil, st, ErrChanged
	}
	return os.NewFile(uintptr(file), name), st, nil
}
