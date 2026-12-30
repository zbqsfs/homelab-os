package main

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
)

func absent(p string) bool {
	_, err := os.Lstat(p)
	if err == nil {
		return false
	}
	need(os.IsNotExist(err), "inaccessible")
	return true
}
func trusted(p string) os.FileInfo {
	info, err := os.Lstat(p)
	need(err == nil, "missing-object")
	st, ok := info.Sys().(*syscall.Stat_t)
	need(ok && st.Uid == uint32(os.Geteuid()) && st.Gid == uint32(os.Getegid()), "ownership")
	return info
}
func safeDirectory(path string, m os.FileMode) bool {
	if !m.IsDir() || m&(os.ModeSetuid|os.ModeSetgid) != 0 {
		return false
	}
	if path == "/mnt" || path == "/tmp" {
		return m == os.ModeDir|os.ModeSticky|0777 || m&os.ModeSticky == 0 && m.Perm()&0022 == 0
	}
	return m&os.ModeSticky == 0 && m.Perm()&0022 == 0
}
func folder(p string, private bool) {
	need(filepath.IsAbs(p) && filepath.Clean(p) == p && safePath.MatchString(p), "directory-path")
	for d := p; d != "/"; d = filepath.Dir(d) {
		if (runtime.GOOS == "darwin" || os.Geteuid() != 0) && d == filepath.Clean(os.TempDir()) {
			break
		}
		info := trusted(d)
		need(safeDirectory(d, info.Mode()), "directory")
		if d == p && private {
			need(info.Mode().Perm() == 0700, "directory-mode")
		}
	}
}
func metadata(path string, mode os.FileMode) os.FileInfo {
	st := trusted(path)
	need(st.Mode().IsRegular() && st.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) == 0 && st.Mode().Perm() == mode && st.Sys().(*syscall.Stat_t).Nlink == 1, "file-metadata")
	return st
}
func open(path string, mode os.FileMode) (*os.File, os.FileInfo) {
	info := metadata(path, mode)
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	need(err == nil, "open")
	st, err := f.Stat()
	need(err == nil && os.SameFile(info, st), "file-replaced")
	return f, st
}
func read(path string, mode os.FileMode, max int64) []byte {
	f, st := open(path, mode)
	defer f.Close()
	need(st.Size() <= max, "size")
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	need(err == nil && int64(len(data)) == st.Size(), "file-content")
	return data
}
func checksum(path string, mode os.FileMode) string {
	f, st := open(path, mode)
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	need(err == nil && n == st.Size(), "digest")
	return fmt.Sprintf("%x", h.Sum(nil))
}
func names(p string) []string {
	infos, err := os.ReadDir(p)
	need(err == nil, "directory-read")
	out := make([]string, 0, len(infos))
	for _, entry := range infos {
		out = append(out, entry.Name())
	}
	return out
}
func exact(p string, want []string) {
	data := slices.Clone(want)
	slices.Sort(data)
	need(slices.Equal(names(p), data), "unexpected-files")
}
func syncDir(p string) {
	d, err := os.Open(p)
	need(err == nil, "sync-open")
	defer d.Close()
	need(d.Sync() == nil, "sync-directory")
}
func mkdir(p string) {
	folder(filepath.Dir(p), false)
	need(os.Mkdir(p, 0700) == nil, "mkdir")
	syncDir(filepath.Dir(p))
	folder(p, true)
}
func create(p string, b []byte, mode os.FileMode) {
	parent := filepath.Dir(p)
	folder(parent, false)
	need(absent(p), "refuse-overwrite")
	tmp, err := os.CreateTemp(parent, ".hl-suite-write-")
	need(err == nil, "create")
	defer tmp.Close()
	// Failed writes never replace an existing file. Incomplete temporary files must be inspected.
	_, err = tmp.Write(b)
	need(err == nil && tmp.Chmod(mode) == nil && tmp.Sync() == nil, "persist")
	need(tmp.Close() == nil && checksum(tmp.Name(), mode) == sum(b), "persist-digest")
	renameFresh(tmp.Name(), p)
	syncDir(parent)
}
func removeKnown(p, digest string, mode os.FileMode) {
	folder(filepath.Dir(p), false)
	need(checksum(p, mode) == digest, "refuse-remove")
	need(os.Remove(p) == nil, "unlink-known")
	syncDir(filepath.Dir(p))
}
func checkTree(root string, files map[string]File) {
	folder(root, true)
	dirs := map[string]bool{}
	for rel := range files {
		need(filepath.IsLocal(rel) && filepath.Clean(rel) == rel && rel != "." && safePath.MatchString("/"+rel), "package-path")
		for parent := filepath.Dir(rel); parent != "."; parent = filepath.Dir(parent) {
			dirs[parent] = true
		}
	}
	count := 0
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		need(err == nil, "tree-read")
		if p == root {
			return nil
		}
		rel := strings.TrimPrefix(p, root+"/")
		if d.IsDir() {
			need(dirs[rel], "foreign-directory")
			folder(p, true)
			return nil
		}
		expected, ok := files[rel]
		need(ok, "foreign-file")
		if expected.Hash == "" {
			metadata(p, expected.Mode)
		} else {
			need(checksum(p, expected.Mode) == expected.Hash, "file-drift")
		}
		count++
		return nil
	})
	need(err == nil && count == len(files), "incomplete-tree")
}
func (e *Engine) file(p string) []byte {
	v, ok := e.spec.Files[p]
	need(ok, "package-file")
	b := read(join(e.base, p), v.Mode, 128<<20)
	need(sum(b) == v.Hash, "package-drift")
	return b
}
func (e *Engine) checkKit() {
	folder(e.base, true)
	need(!strings.HasPrefix(e.base, app+"/") && !strings.HasPrefix(e.base, suite+"/") && !strings.HasPrefix(e.base, book+"/"), "package-location")
	files := map[string]File{"hl-suite": {"", 0700}}
	for k, v := range e.spec.Files {
		files[k] = v
	}
	checkTree(e.base, files)
	need(trim(run("gateway-package", e.gateway(), "package")) == "OK bundle "+e.spec.New.ID, "package-version")
}
func (e *Engine) profile(dir string) string {
	folder(dir, true)
	out := []string{}
	for _, p := range []string{"auth.json", "site.json", "observe.json"} {
		out = append(out, checksum(join(dir, p), 0600))
	}
	return hash(out)
}
func (e *Engine) revision(s State) Release {
	if s.Release == e.spec.New.ID {
		return e.spec.New
	}
	need(e.spec.Previous != nil && s.Release == e.spec.Old.ID, "unrecognized-release")
	return e.spec.Old
}
func (e *Engine) state() State {
	need(absent(vol+"/.homelab-cleanup.json"), "pending-cleanup")
	if absent(book) {
		need(absent(app), "unowned-installation")
		return State{Phase: "clean"}
	}
	folder(book, true)
	need(absent(book+"/pending.json"), "pending-core-transaction")
	var s State
	data := read(book+"/state.json", 0600, 2<<20)
	decoded(data, &s)
	need(string(read(book+"/owner", 0600, 512)) == "manual-v1 "+sum([]byte(e.args.Device))+"\n", "ledger-owner")
	need(s.Manual && rev32.MatchString(s.Revision) && slices.Contains([]string{"installed", "disabled", "retained"}, s.Phase), "core-state")
	checkCommit(data, read(book+"/"+s.Revision+".json", 0600, 2<<20))
	r := e.revision(s)
	entries := map[string]File{"auth.json": {"", 0600}, "observe.json": {"", 0600}, "site.json": {"", 0600}}
	if !absent(app + "/history.db") {
		entries["history.db"] = File{"", 0600}
	}
	if s.Phase != "retained" {
		for n, h := range r.Assets {
			m := os.FileMode(0600)
			if n == "homelab-observe" && s.Phase == "installed" {
				m = 0700
			}
			entries[n] = File{h, m}
		}
	}
	for _, suffix := range []string{"-shm", "-wal", "-journal"} {
		if !absent(app + "/history.db" + suffix) {
			entries["history.db"+suffix] = File{"", 0600}
		}
	}
	var ledger struct {
		Files map[string]struct {
			SHA256   string
			Mode     os.FileMode
			UID, GID uint32
			Link     string
		}
	}
	decoded(data, &ledger)
	for path, f := range ledger.Files {
		k := strings.TrimPrefix(path, strings.TrimPrefix(app, "/")+"/")
		v, ok := entries[k]
		if k == "site.json" || k == "observe.json" {
			v.Hash = f.SHA256
			entries[k] = v
		}
		need(k != path && ok && f.Link == "" && f.UID == 0 && f.GID == 0 && f.Mode == v.Mode && hex64.MatchString(f.SHA256) && (v.Hash == "" || v.Hash == f.SHA256), "unknown-ledger-entry")
	}
	for k := range entries {
		if k == "history.db" || strings.HasPrefix(k, "history.db-") {
			continue
		}
		_, ok := ledger.Files[strings.TrimPrefix(app, "/")+"/"+k]
		need(ok, "missing-ledger-entry")
	}
	checkTree(app, entries)
	return s
}
func (e *Engine) history() string {
	for _, s := range []string{"-shm", "-wal", "-journal"} {
		need(absent(app+"/history.db"+s), "database-in-use")
	}
	if absent(app + "/history.db") {
		return ""
	}
	return checksum(app+"/history.db", 0600)
}
