package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"homelab-agent/cmd/hl-inputs/publisher"

	"golang.org/x/sys/unix"
)

const readerDir = "hl-mihomo-read"
const inbox = "hl-collector"
const view = "mihomo.view"

type diskStore struct{ *publisher.Dir }

func openDisk(op string) (*diskStore, error) {
	d, e := publisher.Open(readerDir, op)
	if e != nil {
		return nil, invalid
	}
	return &diskStore{d}, nil
}

func (d *diskStore) public() (ed25519.PublicKey, error) {
	seed, _, e := publisher.Regular(d.FD, "mihomo.seed", 32)
	if e != nil || len(seed) != 32 || [32]byte(seed) == [32]byte{} {
		return nil, invalid
	}
	defer clear(seed)
	c := credentials{seed: [32]byte(seed)}
	return c.public(), nil
}
func (d *diskStore) read() (credentials, error) {
	var id credentials
	dir, e := publisher.Directory(d.Base, readerDir, false)
	if e != nil {
		return id, invalid
	}
	defer unix.Close(dir)
	if !publisher.Same(d.FD, dir) {
		return id, invalid
	}
	out, e := publisher.Directory(d.RAM, inbox, true)
	if e != nil {
		return id, invalid
	}
	defer unix.Close(out)
	cfg, e := publisher.Directory(d.Base, inbox, false)
	if e != nil {
		return id, invalid
	}
	defer unix.Close(cfg)
	seed, c, e := publisher.Regular(dir, "mihomo.seed", 32)
	if e != nil || len(seed) != 32 || [32]byte(seed) == [32]byte{} {
		return id, invalid
	}
	defer clear(seed)
	id.seed = [32]byte(seed)
	conf, m, e := publisher.Regular(cfg, "sources.json", 8192)
	if e != nil || publisher.Manifest(conf, d.Machine, "mihomo", id.public()) != nil {
		return credentials{}, invalid
	}
	h := sha256.New()
	raw, st, e := publisher.Regular(dir, "endpoint.json", 1024)
	if e == nil {
		if id.controller, e = decodeSettings(raw); e != nil {
			return credentials{}, invalid
		}
		h.Write(raw)
		fmt.Fprintf(h, "/%d/%d/%d/%d", st.Dev, st.Ino, st.Ctim.Sec, st.Ctim.Nsec)
	} else if !errors.Is(e, unix.ENOENT) {
		return credentials{}, invalid
	}
	h.Write(conf)
	for _, st := range []unix.Stat_t{c, m} {
		fmt.Fprintf(h, "/%d/%d/%d/%d", st.Dev, st.Ino, st.Ctim.Sec, st.Ctim.Nsec)
	}
	var info unix.Stat_t
	if unix.Fstat(out, &info) != nil {
		return credentials{}, invalid
	}
	fmt.Fprintf(h, "/%d/%d", info.Dev, info.Ino)
	id.generation = [32]byte(h.Sum(nil))
	return id, nil
}
func prior(fd int, pk ed25519.PublicKey) (bool, int64, error) {
	b, st, e := publisher.Regular(fd, view, limit+64)
	if errors.Is(e, unix.ENOENT) {
		return false, 0, nil
	}
	if e != nil || len(b) <= 64 || !ed25519.Verify(pk, append([]byte(contextTag), b[64:]...), b[:64]) {
		return false, 0, invalid
	}
	var latest struct{ Updated int64 }
	if json.Unmarshal(b[64:], &latest) != nil {
		return false, 0, invalid
	}
	var now unix.Stat_t
	if unix.Fstatat(fd, view, &now, unix.AT_SYMLINK_NOFOLLOW) != nil || now.Dev != st.Dev || now.Ino != st.Ino || now.Nlink != 1 {
		return false, 0, invalid
	}
	return true, latest.Updated, nil
}
func (d *diskStore) withdraw(pk ed25519.PublicKey) error {
	out, e := publisher.Directory(d.RAM, inbox, true)
	if e != nil {
		return invalid
	}
	defer unix.Close(out)
	found, _, e := prior(out, pk)
	if e != nil || !found {
		return e
	}
	return unix.Unlinkat(out, view, 0)
}
func (d *diskStore) publish(id credentials, b []byte) error {
	out, e := publisher.Directory(d.RAM, inbox, true)
	if e != nil {
		return invalid
	}
	defer unix.Close(out)
	nonce := make([]byte, 12)
	if _, e = rand.Read(nonce); e != nil {
		return invalid
	}
	temp := ".mihomo." + hex.EncodeToString(nonce)
	if publisher.Create(out, temp, b) != nil {
		return invalid
	}
	defer unix.Unlinkat(out, temp, 0)
	id2, e := d.read()
	if e != nil || id2 != id {
		return invalid
	}
	curr, e := publisher.Directory(d.RAM, inbox, true)
	if e != nil {
		return invalid
	}
	defer unix.Close(curr)
	if !publisher.Same(curr, out) {
		return invalid
	}
	found, when, e := prior(out, id.public())
	if e != nil {
		return invalid
	}
	flags := uint(unix.RENAME_NOREPLACE)
	var body struct{ Updated int64 }
	if len(b) <= 64 || !ed25519.Verify(id.public(), append([]byte(contextTag), b[64:]...), b[:64]) || json.Unmarshal(b[64:], &body) != nil || body.Updated <= when || body.Updated <= time.Now().UnixMilli()-8000 || body.Updated > time.Now().UnixMilli() {
		return invalid
	}
	if found {
		flags = 0
	}
	if unix.Renameat2(out, temp, out, view, flags) != nil {
		return invalid
	}
	return nil
}
