package testshare

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	maxFile     = 32 << 20
	maxTotal    = 128 << 20
	maxEntries  = 128
	trashPrefix = ".hl-trash-"
)

var safeLeaf = regexp.MustCompile(`^[a-zA-Z0-9_\p{Han}][a-zA-Z0-9_.\p{Han}-]*$`)

func validLeaf(name string) bool {
	if len(name) > 120 || !safeLeaf.MatchString(name) || strings.Contains(name, "..") || strings.HasSuffix(name, ".") {
		return false
	}
	first, _, _ := strings.Cut(strings.ToUpper(name), ".")
	switch first {
	case "CON", "NUL", "AUX", "PRN":
		return false
	}
	return !(len(first) == 4 && (strings.HasPrefix(first, "COM") || strings.HasPrefix(first, "LPT")) && first[3] >= '0' && first[3] <= '9')
}

type Entry struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Version string `json:"version"`
	TrashID string `json:"trashId,omitempty"`
}

type Share struct {
	location        Location
	dir, markerFile *os.File
	original, lock  unix.Stat_t
	mounted         func() error
}

// Open verifies an explicit pre-mounted volume and an existing, marked folder.
// No target is created or inferred from an observation site or home directory.
func Open(l Location) (*Share, error) {
	if !l.valid() {
		return nil, ErrMount
	}
	fd, err := unix.Open(l.Mount, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrMount
	}
	defer unix.Close(fd)
	if err := l.verifyMount(fd); err != nil {
		return nil, err
	}
	return openDedicated(fd, l, func() error { return l.verifyMount(fd) })
}

// The caller keeps the original mount descriptor only for admission. Later
// checks use the held directory descriptor and independently verify its path.
func openDedicated(base int, l Location, admit func() error) (*Share, error) {
	if !l.valid() {
		return nil, ErrMount
	}
	if err := admit(); err != nil {
		return nil, err
	}
	fd, err := openAt(base, l.Dir, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, ErrUnsafe
	}
	d := os.NewFile(uintptr(fd), l.Dir)
	var dir unix.Stat_t
	if unix.Fstat(fd, &dir) != nil || dir.Mode != unix.S_IFDIR|0700 || dir.Uid != uint32(os.Geteuid()) {
		d.Close()
		return nil, ErrUnsafe
	}
	lock, st, err := regular(fd, marker, unix.O_RDWR)
	if err != nil {
		d.Close()
		return nil, err
	}
	if unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		lock.Close()
		d.Close()
		return nil, ErrBusy
	}
	expected := "homelab-test-share-v1 " + l.Dir + "\n"
	content, err := io.ReadAll(io.LimitReader(lock, 256))
	if err != nil || string(content) != expected {
		lock.Close()
		d.Close()
		return nil, ErrUnsafe
	}
	return &Share{location: l, dir: d, markerFile: lock, original: dir, lock: st}, nil
}
func (s *Share) Close() error {
	err := s.markerFile.Close()
	if e := s.dir.Close(); err == nil {
		err = e
	}
	return err
}

func (s *Share) fd() int { return int(s.dir.Fd()) }
func (s *Share) ready() error {
	var parent, markerInfo unix.Stat_t
	if unix.Fstat(s.fd(), &parent) != nil || parent.Mode != s.original.Mode || parent.Uid != s.original.Uid || !sameInode(parent, s.original) ||
		unix.Fstatat(s.fd(), marker, &markerInfo, unix.AT_SYMLINK_NOFOLLOW) != nil || !sameVersion(markerInfo, s.lock) {
		return ErrChanged
	}
	if s.mounted != nil {
		return s.mounted()
	}
	base, e := unix.Open(s.location.Mount, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if e != nil {
		return ErrMount
	}
	defer unix.Close(base)
	if err := s.location.verifyMount(base); err != nil {
		return err
	}
	var live unix.Stat_t
	if unix.Fstatat(base, s.location.Dir, &live, unix.AT_SYMLINK_NOFOLLOW) != nil || !sameInode(parent, live) {
		return ErrChanged
	}
	return nil
}

func decode(path string) (Entry, error) {
	if validLeaf(path) {
		return Entry{Name: path}, nil
	}
	suffix, ok := strings.CutPrefix(path, trashPrefix)
	id, b64, sep := strings.Cut(suffix, "-")
	if !ok || !sep || len(id) != 32 {
		return Entry{}, ErrUnsafe
	}
	if _, err := hex.DecodeString(id); err != nil {
		return Entry{}, ErrUnsafe
	}
	b, err := base64.RawURLEncoding.DecodeString(b64)
	if err != nil || !validLeaf(string(b)) || base64.RawURLEncoding.EncodeToString(b) != b64 {
		return Entry{}, ErrUnsafe
	}
	return Entry{Name: string(b), TrashID: id}, nil
}
func pathOf(e Entry) string {
	if e.TrashID == "" {
		return e.Name
	}
	return trashPrefix + e.TrashID + "-" + base64.RawURLEncoding.EncodeToString([]byte(e.Name))
}

func (s *Share) check(path string, st unix.Stat_t) error {
	var cur unix.Stat_t
	if unix.Fstatat(s.fd(), path, &cur, unix.AT_SYMLINK_NOFOLLOW) != nil || !sameVersion(cur, st) {
		return ErrChanged
	}
	return nil
}
func (s *Share) read(path string, dst io.Writer) (Entry, unix.Stat_t, error) {
	e, err := decode(path)
	if err != nil {
		return e, unix.Stat_t{}, err
	}
	f, st, err := regular(s.fd(), path, unix.O_RDONLY)
	if err != nil {
		return e, st, err
	}
	defer f.Close()
	if st.Size < 0 || st.Size > maxFile {
		return e, st, ErrLimit
	}
	h := sha256.New()
	fmt.Fprintf(h, "%s/%d/%d/%d/%d/%d/%d/%d\x00", path, st.Dev, st.Ino, st.Size, st.Ctim.Sec, st.Ctim.Nsec, st.Mtim.Sec, st.Mtim.Nsec)
	n, err := io.Copy(io.MultiWriter(h, dst), io.LimitReader(f, maxFile+1))
	if err != nil || n != st.Size || s.check(path, st) != nil {
		return e, st, ErrChanged
	}
	e.Size = st.Size
	e.Version = hex.EncodeToString(h.Sum(nil))
	return e, st, nil
}

// A public inventory includes a content version for every entry. Internal
// collision and quota checks only need metadata, avoiding repeated reads of
// unrelated files from the share. Operations still hash their entire target.
func (s *Share) List() ([]Entry, error) { return s.list("", unix.Stat_t{}, true) }

func (s *Share) inspect(path string, versions bool) (Entry, error) {
	if versions {
		e, _, err := s.read(path, io.Discard)
		return e, err
	}
	e, err := decode(path)
	if err != nil {
		return e, err
	}
	f, st, err := regular(s.fd(), path, unix.O_RDONLY)
	if err != nil {
		return e, err
	}
	defer f.Close()
	if st.Size < 0 || st.Size > maxFile {
		return e, ErrLimit
	}
	e.Size = st.Size
	return e, s.check(path, st)
}

func (s *Share) list(skip string, tmp unix.Stat_t, versions bool) ([]Entry, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	fd, err := openAt(s.fd(), ".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, ErrUnsafe
	}
	dir := os.NewFile(uintptr(fd), ".")
	defer dir.Close()
	names, err := dir.Readdirnames(maxEntries + 3)
	if err != nil && err != io.EOF {
		return nil, ErrUnsafe
	}
	out := []Entry{}
	var total int64
	for _, path := range names {
		if path == marker {
			continue
		}
		if path == skip {
			if s.check(skip, tmp) != nil {
				return nil, ErrChanged
			}
			continue
		}
		if len(out) >= maxEntries {
			return nil, ErrLimit
		}
		e, err := s.inspect(path, versions)
		if err != nil {
			return nil, err
		}
		total += e.Size
		if total > maxTotal {
			return nil, ErrLimit
		}
		for _, old := range out {
			if (e.TrashID == "" && old.TrashID == "" && strings.EqualFold(old.Name, e.Name)) || (e.TrashID != "" && e.TrashID == old.TrashID) {
				return nil, ErrExists
			}
		}
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b Entry) int { return strings.Compare(pathOf(a), pathOf(b)) })
	if err := s.ready(); err != nil {
		return nil, err
	}
	return out, nil
}
