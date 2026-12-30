package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"homelab-agent/cmd/hl-inputs/publisher"

	"golang.org/x/sys/unix"
)

// Works under a private VM test root. Never calls openDisk or d.bind, never
// opens product UUID, production keys, endpoints or persistent collector data.
func TestInputsLinuxFiles(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("root ownership checks require Linux root")
	}
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "isolated")
	if os.Mkdir(dir, 0700) != nil {
		t.Fatal("temporary directory")
	}
	fd, e := unix.Open(dir, unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if e != nil {
		t.Fatal("temporary directory")
	}
	defer unix.Close(fd)
	now := time.Now()
	seed := [32]byte{0x23}
	other := [32]byte{0x25}
	key := public(seed)
	id := "nav"
	name := "nav.view"
	clean, e := project(id, sample(id, now.Unix()), now)
	if e != nil {
		t.Fatal("sample")
	}
	signed := sign(id, seed, clean)
	if publisher.Create(fd, "trial", signed) != nil || publisher.Create(fd, "trial", signed) == nil || unix.Renameat2(fd, "trial", fd, name, unix.RENAME_NOREPLACE) != nil {
		t.Fatal("exclusive write or atomic rename")
	}
	priorBody, e := prior(fd, id, key)
	if e != nil || !bytes.Equal(priorBody, clean) {
		t.Fatal("signed body")
	}
	if _, e := prior(fd, id, public(other)); e == nil {
		t.Fatal("wrong publisher")
	}
	path := filepath.Join(dir, name)
	if os.Chmod(path, 0644) != nil {
		t.Fatal("chmod")
	}
	if _, _, e := publisher.Regular(fd, name, limit); e == nil {
		t.Fatal("mode")
	}
	if os.Chmod(path, 0600) != nil || os.Link(path, path+".other") != nil {
		t.Fatal("hardlink")
	}
	if _, _, e := publisher.Regular(fd, name, limit); e == nil {
		t.Fatal("hardlink read")
	}
	if os.Remove(path) != nil || os.Symlink(name+".other", path) != nil {
		t.Fatal("symlink")
	}
	if _, _, e := publisher.Regular(fd, name, limit); e == nil {
		t.Fatal("symlink followed")
	}
	if _, _, e := publisher.Regular(fd, "../anything", limit); e == nil {
		t.Fatal("escaped root")
	}
}
func TestInputsCannotManageOtherPublishers(t *testing.T) {
	tmp := t.TempDir()
	fd, e := unix.Open(tmp, unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if e != nil {
		t.Fatal("test directory")
	}
	defer unix.Close(fd)
	d := &diskStore{&publisher.Dir{FD: fd, Base: tmp, RAM: tmp}}
	for _, id := range []string{"ha", "mihomo"} {
		for _, op := range []string{"init", "public", "withdraw"} {
			if keyCommand(d, op, id) == nil {
				t.Fatal("foreign key command", op, id)
			}
		}
		if _, e := d.seed(id); e == nil {
			t.Fatal("foreign key read")
		}
		if _, e := prior(fd, id, public([32]byte{23})); e == nil {
			t.Fatal("foreign view")
		}
	}
	if a, e := os.ReadDir(tmp); e != nil || len(a) != 0 {
		t.Fatal("unexpected output")
	}
}
