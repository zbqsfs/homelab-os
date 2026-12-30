package publisher

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

const base = "/mnt/hl-data"
const safeflags = unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
const noLinks = unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS

type Dir struct {
	FD        int
	Base, RAM string
	Machine   string
}

func childName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\x00")
}
func Directory(base, name string, ram bool) (int, error) {
	if !childName(name) {
		return -1, invalid
	}
	root, e := unix.Openat2(unix.AT_FDCWD, base, &unix.OpenHow{Flags: safeflags | unix.O_RDONLY | unix.O_DIRECTORY, Resolve: noLinks})
	if e != nil {
		return -1, invalid
	}
	defer unix.Close(root)
	var st unix.Stat_t
	var fs unix.Statfs_t
	if unix.Fstat(root, &st) != nil || st.Uid != 0 || st.Gid != 0 || unix.Fstatfs(root, &fs) != nil {
		return -1, invalid
	}
	if ram {
		if fs.Type != unix.TMPFS_MAGIC || st.Mode != (unix.S_IFDIR|01777) {
			return -1, invalid
		}
	} else if fs.Type != unix.EXT4_SUPER_MAGIC || st.Mode&0022 != 0 {
		return -1, invalid
	}
	dir, e := unix.Openat2(root, name, &unix.OpenHow{Flags: safeflags | unix.O_RDONLY | unix.O_DIRECTORY, Resolve: noLinks | unix.RESOLVE_BENEATH | unix.RESOLVE_NO_XDEV})
	if e != nil {
		return -1, invalid
	}
	if unix.Fstat(dir, &st) != nil || st.Uid != 0 || st.Gid != 0 || st.Mode != (unix.S_IFDIR|0700) {
		unix.Close(dir)
		return -1, invalid
	}
	return dir, nil
}
func Same(a, b int) bool {
	var x, y unix.Stat_t
	return unix.Fstat(a, &x) == nil && unix.Fstat(b, &y) == nil && x.Ino == y.Ino && x.Dev == y.Dev
}
func Open(readerDir, op string) (*Dir, error) {
	if (readerDir != "hl-inputs" && readerDir != "hl-mihomo-read") || os.Geteuid() != 0 {
		return nil, invalid
	}
	var root, vol unix.Stat_t
	if unix.Stat("/", &root) != nil || unix.Lstat(base, &vol) != nil || root.Dev == vol.Dev {
		return nil, invalid
	}
	fd, e := Directory(base, readerDir, false)
	if e != nil {
		return nil, invalid
	}
	if op != "public" && op != "check" && unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB) != nil {
		unix.Close(fd)
		return nil, invalid
	}
	dmi, e := os.ReadFile("/sys/class/dmi/id/product_uuid")
	if e != nil || len(strings.TrimSpace(string(dmi))) != 36 {
		unix.Close(fd)
		return nil, invalid
	}
	uuid := strings.ToLower(strings.TrimSpace(string(dmi)))
	return &Dir{FD: fd, Base: base, RAM: "/tmp", Machine: fmt.Sprintf("%x", sha256.Sum256([]byte(uuid)))}, nil
}
func (d *Dir) Close() { unix.Close(d.FD) }
func Regular(dir int, name string, max int64) ([]byte, unix.Stat_t, error) {
	var st unix.Stat_t
	if !childName(name) || max < 1 {
		return nil, st, invalid
	}
	fd, e := unix.Openat2(dir, name, &unix.OpenHow{Flags: safeflags | unix.O_RDONLY, Resolve: noLinks | unix.RESOLVE_BENEATH | unix.RESOLVE_NO_XDEV})
	if e != nil {
		return nil, st, e
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	if unix.Fstat(fd, &st) != nil || st.Uid != 0 || st.Gid != 0 || st.Mode != (unix.S_IFREG|0600) || st.Nlink != 1 || st.Size < 1 || st.Size > max {
		return nil, st, invalid
	}
	raw, e := io.ReadAll(io.LimitReader(f, max+1))
	var current unix.Stat_t
	if e != nil || int64(len(raw)) != st.Size || unix.Fstatat(dir, name, &current, unix.AT_SYMLINK_NOFOLLOW) != nil || current.Dev != st.Dev || current.Ino != st.Ino || current.Ctim != st.Ctim || current.Nlink != 1 {
		clear(raw)
		return nil, st, invalid
	}
	return raw, st, nil
}

// A newly written file never replaces an existing secret.
func Create(dir int, name string, b []byte) error {
	if !childName(name) || len(b) == 0 {
		return invalid
	}
	fd, e := unix.Openat2(dir, name, &unix.OpenHow{Flags: safeflags | unix.O_WRONLY | unix.O_CREAT | unix.O_EXCL, Mode: 0600, Resolve: noLinks | unix.RESOLVE_BENEATH | unix.RESOLVE_NO_XDEV})
	if e != nil {
		return invalid
	}
	f := os.NewFile(uintptr(fd), name)
	n, e := f.Write(b)
	var st unix.Stat_t
	ok := unix.Fstat(fd, &st) == nil && e == nil && n == len(b) && st.Mode == unix.S_IFREG|0600 && st.Uid == 0 && st.Gid == 0 && st.Nlink == 1 && f.Sync() == nil
	if f.Close() != nil || !ok || unix.Fsync(dir) != nil {
		var current unix.Stat_t
		if unix.Fstatat(dir, name, &current, unix.AT_SYMLINK_NOFOLLOW) == nil && current.Dev == st.Dev && current.Ino == st.Ino && current.Nlink == 1 {
			_ = unix.Unlinkat(dir, name, 0)
		}
		return invalid
	}
	return nil
}
func (d *Dir) Create(name string, b []byte) error { return Create(d.FD, name, b) }

func Harden() error {
	unix.Umask(0077)
	if unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{}) != nil || unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0) != nil || unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) != nil {
		return invalid
	}
	return nil
}
