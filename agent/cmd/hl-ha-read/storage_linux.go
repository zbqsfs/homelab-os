package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const volume = "/mnt/hl-data"
const reader = "hl-ha-read"
const channel = "hl-collector"
const view = "ha.view"

type disk struct {
	dir     int
	machine string
}

const relative = unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV

func child(dir int, name string, flags uint64, mode uint64) (int, error) {
	return unix.Openat2(dir, name, &unix.OpenHow{Flags: flags | unix.O_CLOEXEC | unix.O_NONBLOCK | unix.O_NOFOLLOW, Resolve: relative, Mode: mode})
}

// Both bases are mounts. Accept no mount crossing or symlink below them.
func openDir(name string, ram bool) (int, error) {
	path := volume
	if ram {
		path = "/tmp"
	}
	root, e := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{Flags: unix.O_DIRECTORY | unix.O_RDONLY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if e != nil {
		return -1, refused
	}
	defer unix.Close(root)
	var info, sys unix.Stat_t
	var fs unix.Statfs_t
	if unix.Fstat(root, &info) != nil || info.Uid != 0 || info.Gid != 0 || unix.Fstatfs(root, &fs) != nil {
		return -1, refused
	}
	if ram {
		if fs.Type != unix.TMPFS_MAGIC || info.Mode != unix.S_IFDIR|01777 {
			return -1, refused
		}
	} else if unix.Stat("/", &sys) != nil || info.Dev == sys.Dev || fs.Type != unix.EXT4_SUPER_MAGIC || info.Mode&0022 != 0 {
		return -1, refused
	}
	fd, e := child(root, name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if e != nil {
		return -1, refused
	}
	if unix.Fstat(fd, &info) != nil || info.Mode != unix.S_IFDIR|0700 || info.Uid != 0 || info.Gid != 0 {
		unix.Close(fd)
		return -1, refused
	}
	return fd, nil
}

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

func openStore(op string) (store, error) {
	if os.Geteuid() != 0 {
		return nil, refused
	}
	dmi, e := os.ReadFile("/sys/class/dmi/id/product_uuid")
	uuid := strings.ToLower(strings.TrimSpace(string(dmi)))
	if e != nil || !uuidPattern.MatchString(uuid) {
		return nil, refused
	}
	dir, e := openDir(reader, false)
	if e != nil {
		return nil, refused
	}
	if op != "public" && op != "check" && op != "ticket-digest" && unix.Flock(dir, unix.LOCK_EX|unix.LOCK_NB) != nil {
		unix.Close(dir)
		return nil, refused
	}
	return &disk{dir: dir, machine: hash([]byte(uuid))}, nil
}
func (d *disk) close() { unix.Close(d.dir) }

func sameDir(fd int, name string, ram bool) bool {
	current, e := openDir(name, ram)
	if e != nil {
		return false
	}
	defer unix.Close(current)
	var a, b unix.Stat_t
	return unix.Fstat(current, &a) == nil && unix.Fstat(fd, &b) == nil && a.Dev == b.Dev && a.Ino == b.Ino
}

func private(st unix.Stat_t) bool {
	return st.Mode == unix.S_IFREG|0600 && st.Nlink == 1 && st.Uid == 0 && st.Gid == 0
}

func readAt(dir int, name string, max int) ([]byte, error) {
	fd, e := child(dir, name, unix.O_RDONLY, 0)
	if e != nil {
		return nil, e
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || !private(st) || st.Size < 1 || st.Size > int64(max) {
		return nil, refused
	}
	data, e := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if e != nil || int64(len(data)) != st.Size {
		return nil, refused
	}
	return data, nil
}

func createAt(dir int, name string, data []byte) error {
	fd, e := child(dir, name, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY, 0600)
	if e != nil {
		return refused
	}
	f := os.NewFile(uintptr(fd), name)
	var st unix.Stat_t
	n, err := f.Write(data)
	ok := err == nil && n == len(data) && unix.Fstat(fd, &st) == nil && private(st) && f.Sync() == nil
	if f.Close() != nil || !ok || unix.Fsync(dir) != nil {
		return refused
	}
	return nil
}

func (d *disk) secret(name string, limit int) ([]byte, error) { return readAt(d.dir, name, limit) }
func (d *disk) create(name string, data []byte) error {
	if !sameDir(d.dir, reader, false) || name != "ha.seed" && name != "ticket" {
		return refused
	}
	return createAt(d.dir, name, data)
}

func (d *disk) load() (identity, error) {
	var id identity
	cfg, err := d.secret("endpoint.json", 2048)
	if err != nil || !exact(cfg, &id.server) || !id.server.active() || !sameDir(d.dir, reader, false) {
		return identity{}, refused
	}
	ca, err := d.secret("ca.pem", 16384)
	if err != nil {
		return identity{}, refused
	}
	id.roots = string(ca)
	b, err := d.secret("ticket", 49)
	if err != nil || !ticketOK(string(b)) {
		return identity{}, refused
	}
	id.token = string(b)
	clear(b)
	id.key, err = readSeed(d)
	if err != nil {
		return identity{}, refused
	}
	src, e := openDir(channel, false)
	if e != nil {
		return identity{}, refused
	}
	defer unix.Close(src)
	raw, e := readAt(src, "sources.json", 8192)
	if e != nil || !paired(raw, d.machine, id.public()) {
		return identity{}, refused
	}
	id.binding = hash(raw) + hash(cfg)
	return id, nil
}

// Verify ownership even when a publication is expired. A wrong key or
// malformed file stops both replacement and removal.
func existing(out int, key ed25519.PublicKey) ([]byte, error) {
	data, err := readAt(out, view, ed25519.SignatureSize+maxPayload)
	if errors.Is(err, unix.ENOENT) {
		return nil, nil
	}
	if err != nil || !verify(data, key) {
		return nil, refused
	}
	return data[ed25519.SignatureSize:], nil
}
func (d *disk) remove(key ed25519.PublicKey) error {
	out, e := openDir(channel, true)
	if e != nil {
		return refused
	}
	defer unix.Close(out)
	raw, e := existing(out, key)
	if e != nil || raw == nil {
		return e
	}
	if !sameDir(out, channel, true) {
		return refused
	}
	return unix.Unlinkat(out, view, 0)
}

func (d *disk) put(id identity, data []byte) error {
	out, err := openDir(channel, true)
	if err != nil {
		return refused
	}
	defer unix.Close(out)
	previous, e := existing(out, id.public())
	if e != nil {
		return refused
	}
	if previous != nil {
		if bytes.Equal(previous, data) {
			return nil
		}
		var before, after report
		if json.Unmarshal(previous, &before) != nil || json.Unmarshal(data, &after) != nil || before.Updated >= after.Updated {
			return refused
		}
	}
	var nonce [16]byte
	if _, e = rand.Read(nonce[:]); e != nil {
		return refused
	}
	temp := ".ha-" + hex.EncodeToString(nonce[:])
	if createAt(out, temp, id.sign(data)) != nil {
		return refused
	}
	defer unix.Unlinkat(out, temp, 0)
	active, e := d.load()
	defer clear(active.key[:])
	if e != nil || active != id || !sameDir(out, channel, true) {
		return refused
	}
	current, e := existing(out, id.public())
	if e != nil || !bytes.Equal(previous, current) {
		return refused
	}
	if _, e = decodeReport(data, time.Now()); e != nil {
		return refused
	}
	flags := uint(0)
	if previous == nil {
		flags = unix.RENAME_NOREPLACE
	}
	return unix.Renameat2(out, temp, out, view, flags)
}
