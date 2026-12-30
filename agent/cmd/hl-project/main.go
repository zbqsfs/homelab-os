// Command hl-project signs one bounded projection on a separate collector.
// No API client, credentials, remote command or guest access is provided.
package main

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"homelab-agent/internal/projection"
)

var ttls = map[string]int{"ips": 150, "nav": 300, "status": 180, "ac": 150, "pve": 180, "nas": 300, "ha": 150}
var invalid = errors.New("invalid invocation, permissions or source")

func owned(fi os.FileInfo, mode os.FileMode) bool {
	if fi == nil || fi.Mode() != mode {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid() && (fi.IsDir() || st.Nlink == 1)
}
func invoke(args []string, in io.Reader, out io.Writer) error {
	if len(args) != 3 || ttls[args[1]] == 0 || !filepath.IsAbs(args[2]) {
		return invalid
	}
	op, id, dir := args[0], args[1], args[2]
	actual, e := filepath.EvalSymlinks(dir)
	if e != nil || dir != actual {
		return invalid
	}
	root, e := os.OpenRoot(dir)
	if e != nil {
		return invalid
	}
	defer root.Close()
	fi, e := root.Stat(".")
	if e != nil || !owned(fi, os.ModeDir|0700) {
		return invalid
	}
	name := id + ".seed"
	if op == "init" {
		_, key, e := ed25519.GenerateKey(nil)
		if e != nil {
			return invalid
		}
		f, e := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if e != nil {
			return invalid
		}
		_, e = f.Write(key.Seed())
		if e != nil || f.Sync() != nil {
			f.Close()
			return invalid
		}
		if f.Close() != nil {
			return invalid
		}
	} else if op != "sign" && op != "public" {
		return invalid
	}
	fi, e = root.Lstat(name)
	if e != nil || !owned(fi, 0600) || fi.Size() != ed25519.SeedSize {
		return invalid
	}
	f, e := root.Open(name)
	if e != nil {
		return invalid
	}
	defer f.Close()
	checked, e := f.Stat()
	if e != nil || !os.SameFile(fi, checked) || !owned(checked, 0600) {
		return invalid
	}
	seed, e := io.ReadAll(io.LimitReader(f, ed25519.SeedSize+1))
	if e != nil || len(seed) != ed25519.SeedSize {
		return invalid
	}
	key := ed25519.NewKeyFromSeed(seed)
	if op != "sign" {
		_, e = fmt.Fprintln(out, hex.EncodeToString(key.Public().(ed25519.PublicKey)))
		return e
	}
	const limit = 4 << 20
	b, e := io.ReadAll(io.LimitReader(in, limit+1))
	if e != nil || len(b) > limit || projection.Validate(id, b) != nil {
		return invalid
	}
	at, ok := projection.SampleTime(id, b)
	age := time.Since(at)
	if !ok || age < 0 || age >= time.Duration(ttls[id])*time.Second {
		return invalid
	}
	sig := ed25519.Sign(key, append([]byte("homelab-projection-v1\x00"+id+"\x00"), b...))
	if _, e = out.Write(sig); e != nil {
		return invalid
	}
	_, e = out.Write(b)
	return e
}
func main() {
	if invoke(os.Args[1:], os.Stdin, os.Stdout) != nil {
		fmt.Fprintln(os.Stderr, "hl-project: refused; expected init|public|sign SOURCE ABSOLUTE_PRIVATE_DIRECTORY")
		os.Exit(1)
	}
}
