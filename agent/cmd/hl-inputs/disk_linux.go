package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"time"

	"homelab-agent/cmd/hl-inputs/publisher"
	"homelab-agent/internal/projection"

	"golang.org/x/sys/unix"
)

const readerDir = "hl-inputs"
const inbox = "hl-collector"

type diskStore struct{ *publisher.Dir }

func openDisk(op string) (*diskStore, error) {
	d, e := publisher.Open(readerDir, op)
	if e != nil {
		return nil, invalid
	}
	return &diskStore{d}, nil
}

type binding struct {
	seed       [32]byte
	generation [32]byte
}

func public(seed [32]byte) ed25519.PublicKey {
	key := ed25519.NewKeyFromSeed(seed[:])
	defer clear(key)
	return key.Public().(ed25519.PublicKey)
}
func (d *diskStore) seed(id string) ([32]byte, error) {
	if ttl[id] == 0 {
		return [32]byte{}, invalid
	}
	b, _, e := publisher.Regular(d.FD, id+".seed", 32)
	defer clear(b)
	if e != nil || len(b) != 32 || [32]byte(b) == [32]byte{} {
		return [32]byte{}, invalid
	}
	return [32]byte(b), nil
}
func (d *diskStore) bind(id string) (binding, error) {
	var b binding
	dir, e := publisher.Directory(d.Base, readerDir, false)
	if e != nil {
		return b, invalid
	}
	defer unix.Close(dir)
	if !publisher.Same(d.FD, dir) {
		return b, invalid
	}
	out, e := publisher.Directory(d.RAM, inbox, true)
	if e != nil {
		return b, invalid
	}
	defer unix.Close(out)
	cfg, e := publisher.Directory(d.Base, inbox, false)
	if e != nil {
		return b, invalid
	}
	defer unix.Close(cfg)
	seed, e := d.seed(id)
	if e != nil {
		return b, invalid
	}
	conf, st, e := publisher.Regular(cfg, "sources.json", 8192)
	if e != nil {
		return b, invalid
	}
	if manifest(conf, d.Machine, id, public(seed)) != nil {
		return b, invalid
	}
	h := sha256.New()
	h.Write(conf)
	fmt.Fprintf(h, "/%d/%d/%d/%d", st.Dev, st.Ino, st.Ctim.Sec, st.Ctim.Nsec)
	if unix.Fstat(out, &st) != nil {
		return b, invalid
	}
	fmt.Fprintf(h, "/%d/%d", st.Dev, st.Ino)
	return binding{seed: seed, generation: [32]byte(h.Sum(nil))}, nil
}
func prior(dir int, id string, pk ed25519.PublicKey) ([]byte, error) {
	if ttl[id] == 0 {
		return nil, invalid
	}
	path := id + ".view"
	b, st, e := publisher.Regular(dir, path, limit+64)
	if errors.Is(e, unix.ENOENT) {
		return nil, nil
	}
	if e != nil || len(b) <= 64 || !ed25519.Verify(pk, domain(id, b[64:]), b[:64]) {
		return nil, invalid
	}
	var at unix.Stat_t
	if unix.Fstatat(dir, path, &at, unix.AT_SYMLINK_NOFOLLOW) != nil || at.Dev != st.Dev || at.Ino != st.Ino || at.Nlink != 1 {
		return nil, invalid
	}
	return b[64:], nil
}
func (d *diskStore) withdraw(id string, pk ed25519.PublicKey) error {
	out, e := publisher.Directory(d.RAM, inbox, true)
	if e != nil {
		return invalid
	}
	defer unix.Close(out)
	b, e := prior(out, id, pk)
	if e != nil || len(b) == 0 {
		return e
	}
	return unix.Unlinkat(out, id+".view", 0)
}
func (d *diskStore) publish(id string, b binding, body []byte, guard func() bool) error {
	if validate(id, body, time.Now()) != nil {
		return invalid
	}
	out, e := publisher.Directory(d.RAM, inbox, true)
	if e != nil {
		return invalid
	}
	defer unix.Close(out)
	var nonce [12]byte
	if _, e = rand.Read(nonce[:]); e != nil {
		return invalid
	}
	tmp := "." + id + "." + hex.EncodeToString(nonce[:])
	if publisher.Create(out, tmp, sign(id, b.seed, body)) != nil {
		return invalid
	}
	defer unix.Unlinkat(out, tmp, 0)
	current, e := publisher.Directory(d.RAM, inbox, true)
	if e != nil {
		return invalid
	}
	defer unix.Close(current)
	if !publisher.Same(out, current) {
		return invalid
	}
	old, e := prior(out, id, public(b.seed))
	if e != nil {
		return invalid
	}
	flags := uint(unix.RENAME_NOREPLACE)
	if len(old) != 0 {
		prev, ok := projection.SampleTime(id, old)
		next, valid := projection.SampleTime(id, body)
		if !ok || !valid || next.Before(prev) || (next.Equal(prev) && !bytes.Equal(old, body)) {
			return invalid
		}
		flags = 0
	}
	if target, e := d.bind(id); e != nil || target != b || !guard() || validate(id, body, time.Now()) != nil {
		return invalid
	}
	if bytes.Equal(old, body) {
		return nil
	}
	if unix.Renameat2(out, tmp, out, id+".view", flags) != nil {
		return invalid
	}
	return nil
}
func keyCommand(d *diskStore, op, id string) error {
	if ttl[id] == 0 {
		return invalid
	}
	if op == "init" {
		var seed [32]byte
		defer clear(seed[:])
		if _, e := rand.Read(seed[:]); e != nil || d.Create(id+".seed", seed[:]) != nil {
			return invalid
		}
	}
	seed, e := d.seed(id)
	if e != nil {
		return invalid
	}
	defer clear(seed[:])
	pk := public(seed)
	switch op {
	case "public", "init":
		fmt.Println(hex.EncodeToString(pk))
		return nil
	case "withdraw":
		return d.withdraw(id, pk)
	default:
		return invalid
	}
}
func start(run func([]string) error) {
	os.Clearenv()
	log.SetOutput(io.Discard)
	if publisher.Harden() != nil || run(os.Args[1:]) != nil {
		fmt.Fprintln(os.Stderr, "refused")
		os.Exit(1)
	}
}
