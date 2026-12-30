package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"homelab-agent/cmd/hl-inputs/publisher"

	"golang.org/x/sys/unix"
)

// All files live in a disposable directory. No controller, UCI execution,
// installed key, machine ID, or network connection is needed.
func TestControllerScope(t *testing.T) {
	if _, e := local(context.Background(), settings{}); e == nil {
		t.Fatal("unconfigured controller")
	}
	for _, field := range []string{"", "config", "/etc", "other", "cn_port;"} {
		if _, e := uciGet(context.Background(), field); e == nil {
			t.Fatal("unexpected UCI capability")
		}
	}
	if _, e := (owner{port: 12345}).dial(context.Background(), "tcp", "other.example:12345"); e == nil {
		t.Fatal("non-loopback dial")
	}
}

func TestLocalIdentityAndView(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("root ownership checks require Linux root")
	}
	tmp := t.TempDir()
	fd, e := unix.Open(tmp, unix.O_CLOEXEC|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if e != nil {
		t.Fatal(e)
	}
	defer unix.Close(fd)
	p := filepath.Join(tmp, "mock")
	data := []byte("fixture")
	hash := sha256.Sum256(data)
	digest := hex.EncodeToString(hash[:])
	if os.WriteFile(p, data, 0755) != nil || os.Chmod(p, 0755) != nil {
		t.Fatal("temporary file")
	}
	if _, e := pinned(p, digest); e != nil {
		t.Fatal("valid pin")
	}
	if _, e := pinned(p, testSettings().coreHash); e == nil {
		t.Fatal("cache ignored pin change")
	}
	if os.Chmod(p, 0777) != nil {
		t.Fatal("chmod")
	}
	if _, e := pinned(p, digest); e == nil {
		t.Fatal("writable executable")
	}
	if os.Chmod(p, 0755) != nil || os.Link(p, p+".link") != nil {
		t.Fatal("hard link")
	}
	if _, e := pinned(p, digest); e == nil {
		t.Fatal("linked executable")
	}
	d := diskStore{&publisher.Dir{FD: fd}}
	if publisher.Create(fd, "mihomo.seed", make([]byte, 32)) != nil {
		t.Fatal("temporary seed")
	}
	if _, e := d.public(); e == nil {
		t.Fatal("zero seed")
	}
	id := credentials{seed: [32]byte{9}}
	other := credentials{seed: [32]byte{10}}
	body, e := sample(example())
	if e != nil || publisher.Create(fd, view, id.sign(body)) != nil {
		t.Fatal("signed view")
	}
	if found, when, e := prior(fd, id.public()); e != nil || !found || when <= 0 {
		t.Fatal("valid view")
	}
	if _, _, e := prior(fd, other.public()); e == nil {
		t.Fatal("foreign view")
	}
	if os.Chmod(filepath.Join(tmp, view), 0644) != nil {
		t.Fatal("chmod")
	}
	if _, _, e := prior(fd, id.public()); e == nil {
		t.Fatal("public file")
	}
}
