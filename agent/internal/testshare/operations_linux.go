package testshare

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

func token() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
func capacity(entries []Entry, target string, size int64, add bool) error {
	if add && len(entries) >= maxEntries {
		return ErrLimit
	}
	for _, e := range entries {
		if e.TrashID == "" && strings.EqualFold(e.Name, target) {
			return ErrExists
		}
		if add {
			size += e.Size
		}
	}
	if size > maxTotal {
		return ErrLimit
	}
	return nil
}

// The shared marker serializes tool instances. Atomic no-replace still
// guards exact names against an unrelated writer racing our final check.
func (s *Share) publish(from, to string, st unix.Stat_t, expected []byte) (Entry, error) {
	if err := s.ready(); err != nil {
		return Entry{}, err
	}
	if err := s.check(from, st); err != nil {
		return Entry{}, err
	}
	err := unix.Renameat2(s.fd(), from, s.fd(), to, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.EEXIST) {
		return Entry{}, ErrExists
	}
	if err != nil || s.dir.Sync() != nil {
		return Entry{}, ErrPublish
	}
	digest := sha256.New()
	e, after, err := s.read(to, digest)
	if err != nil || (expected != nil && !bytes.Equal(expected, digest.Sum(nil))) || !sameInode(st, after) || st.Mtim != after.Mtim || st.Size != after.Size || s.ready() != nil {
		return Entry{}, ErrPublish
	}
	return e, nil
}

func (s *Share) Upload(name string, src io.Reader) (Entry, error) {
	if !validLeaf(name) || src == nil {
		return Entry{}, ErrArguments
	}
	all, err := s.list("", unix.Stat_t{}, false)
	if err != nil {
		return Entry{}, err
	}
	if err := capacity(all, name, 0, true); err != nil {
		return Entry{}, err
	}
	tmp := ".hl-incoming-" + token()
	fd, err := openAt(s.fd(), tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0600)
	if err != nil {
		return Entry{}, ErrUnsafe
	}
	f := os.NewFile(uintptr(fd), tmp)
	var initial unix.Stat_t
	defer func() {
		var cur unix.Stat_t
		// Never unlink an unexpected replacement at our staging path.
		if unix.Fstatat(s.fd(), tmp, &cur, unix.AT_SYMLINK_NOFOLLOW) == nil && sameInode(cur, initial) && owned(cur) {
			unix.Unlinkat(s.fd(), tmp, 0)
		}
		f.Close()
	}()
	if unix.Fstat(fd, &initial) != nil || !owned(initial) {
		return Entry{}, ErrUnsafe
	}
	digest := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, digest), io.LimitReader(src, maxFile+1))
	if err != nil {
		return Entry{}, err
	}
	if n > maxFile {
		return Entry{}, ErrLimit
	}
	var current unix.Stat_t
	if f.Sync() != nil || unix.Fstat(fd, &current) != nil || !owned(current) || current.Size != n || !sameInode(initial, current) {
		return Entry{}, ErrUnsafe
	}
	all, err = s.list(tmp, current, false)
	if err != nil {
		return Entry{}, err
	}
	if err := capacity(all, name, n, true); err != nil {
		return Entry{}, err
	}
	return s.publish(tmp, name, current, digest.Sum(nil))
}

func (s *Share) target(name, version string, trash bool, dst io.Writer) (Entry, unix.Stat_t, error) {
	if name == "" || version == "" {
		return Entry{}, unix.Stat_t{}, ErrArguments
	}
	all, err := s.list("", unix.Stat_t{}, false)
	if err != nil {
		return Entry{}, unix.Stat_t{}, err
	}
	for _, entry := range all {
		if !trash && (entry.Name != name || entry.TrashID != "") || trash && entry.TrashID != name {
			continue
		}
		actual, st, err := s.read(pathOf(entry), dst)
		if err != nil || actual.Version != version {
			return Entry{}, unix.Stat_t{}, ErrChanged
		}
		return actual, st, nil
	}
	return Entry{}, unix.Stat_t{}, ErrChanged
}
func (s *Share) Download(name, version string, dst io.Writer) error {
	if !validLeaf(name) || dst == nil {
		return ErrArguments
	}
	var snapshot bytes.Buffer
	if _, _, err := s.target(name, version, false, &snapshot); err != nil {
		return err
	}
	if err := s.ready(); err != nil {
		return err
	}
	_, err := snapshot.WriteTo(dst)
	return err
}
func (s *Share) Rename(name, to, version string) (Entry, error) {
	if !validLeaf(name) || !validLeaf(to) {
		return Entry{}, ErrArguments
	}
	e, st, err := s.target(name, version, false, io.Discard)
	if err != nil {
		return Entry{}, err
	}
	return s.moveTo(e, to, st)
}
func (s *Share) moveTo(e Entry, to string, st unix.Stat_t) (Entry, error) {
	all, err := s.list("", unix.Stat_t{}, false)
	if err != nil {
		return Entry{}, err
	}
	if err := capacity(all, to, 0, false); err != nil {
		return Entry{}, err
	}
	return s.publish(pathOf(e), to, st, nil)
}

type TrashPlan struct {
	Location     Location `json:"location"`
	Target       Entry    `json:"target"`
	Confirmation string   `json:"confirm"`
}

func (s *Share) Preview(name, version string) (TrashPlan, error) {
	if !validLeaf(name) {
		return TrashPlan{}, ErrArguments
	}
	e, _, err := s.target(name, version, false, io.Discard)
	if err != nil {
		return TrashPlan{}, err
	}
	l := s.location
	digest := sha256.Sum256([]byte(strings.Join([]string{"trash-v1", l.Device, l.Mount, l.Dir, name, version}, "\x00")))
	return TrashPlan{l, e, fmt.Sprintf("%x", digest)}, nil
}
func (s *Share) Trash(name, version, confirm string) (Entry, error) {
	plan, err := s.Preview(name, version)
	if err != nil {
		return Entry{}, err
	}
	if confirm != plan.Confirmation {
		return Entry{}, ErrChanged
	}
	e, st, err := s.target(name, version, false, io.Discard)
	if err != nil {
		return Entry{}, err
	}
	e.TrashID = token()
	return s.publish(name, pathOf(e), st, nil)
}
func (s *Share) Restore(id, version string) (Entry, error) {
	e, st, err := s.target(id, version, true, io.Discard)
	if err != nil {
		return Entry{}, err
	}
	return s.moveTo(e, e.Name, st)
}
