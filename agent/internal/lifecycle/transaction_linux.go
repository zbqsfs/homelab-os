package lifecycle

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
	"syscall"
)

const (
	current = ledger + "/state.json"
	pending = ledger + "/pending.json"
	objects = ledger + "/objects"
)

type transaction struct {
	Operation string `json:"operation"`
	Before    state  `json:"before"`
	After     state  `json:"after"`
}

func revision() string {
	var id [16]byte
	rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

func validID(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 16
}

func verifyEntry(r tree, path string, expected entry) error {
	e, _, err := inspect(r, path, maxImage)
	if os.IsNotExist(err) && expected == (entry{}) {
		return nil
	}
	if err != nil || e != expected {
		return fmt.Errorf("ownership conflict at %s", path)
	}
	return nil
}
func readState(r tree) (state, error) {
	e, b, err := inspect(r, current, maxMetadata)
	if os.IsNotExist(err) {
		return state{Phase: "clean", Files: map[string]entry{}}, nil
	}
	var s state
	if err != nil || e.Mode != 0600 || e.UID != uint32(os.Geteuid()) || json.Unmarshal(b, &s) != nil || !validID(s.Revision) {
		return s, errors.New("cannot trust state manifest")
	}
	return s, s.validate()
}
func readTx(r tree, path string) (transaction, error) {
	var tx transaction
	e, b, err := inspect(r, path, maxMetadata)
	if err != nil || e.Mode != 0600 || e.UID != uint32(os.Geteuid()) || json.Unmarshal(b, &tx) != nil || !validID(tx.After.Revision) {
		return tx, errors.New("cannot trust transaction")
	}
	if err := tx.Before.validate(); err != nil {
		return tx, err
	}
	return tx, tx.After.validate()
}

func fsyncDir(r tree, path string) error {
	d, err := r.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
func mkdirPrivate(r tree, path string) error {
	f, err := r.Lstat(path)
	if os.IsNotExist(err) {
		if err := r.Mkdir(path, 0700); err != nil {
			return err
		}
		return fsyncDir(r, filepath.Dir(path))
	}
	if err != nil || !f.IsDir() || f.Mode().Perm() != 0700 || f.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("unsafe existing private directory %s", path)
	}
	return nil
}

// replace installs a fully synced file. New paths use an exclusive rename so a
// concurrent creation cannot be replaced between the precheck and publication.
func replace(r tree, path string, b []byte, e entry, exclusive bool) error {
	dir := filepath.Dir(path)
	tmp := filepath.Join(dir, ".hlctl-"+revision())
	if e.Link != "" {
		if err := r.Symlink(e.Link, tmp); err != nil {
			return err
		}
	} else {
		f, err := r.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, err = f.Write(b)
		if err == nil {
			err = f.Chmod(e.Mode)
		}
		if err == nil {
			err = f.Sync()
		}
		closeErr := f.Close()
		if err = errors.Join(err, closeErr); err != nil {
			return errors.Join(err, r.Remove(tmp))
		}
	}
	if exclusive {
		// The temporary and final names share a directory. Publish once
		// without a crash window containing two links to the same inode.
		parent, err := r.Open(dir)
		if err != nil {
			return errors.Join(err, r.Remove(tmp))
		}
		defer parent.Close()
		fd := int(parent.Fd())
		if err := unix.Renameat2(fd, filepath.Base(tmp), fd, filepath.Base(path), unix.RENAME_NOREPLACE); err != nil {
			return errors.Join(err, r.Remove(tmp))
		}
	} else if err := r.Rename(tmp, path); err != nil {
		return errors.Join(err, r.Remove(tmp))
	}
	return fsyncDir(r, dir)
}

func writeJSON(r tree, path string, value any, exclusive bool) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return replace(r, path, b, dataEntry(b, 0600), exclusive)
}

func changed(before, after state) []string {
	paths := maps.Clone(before.Files)
	maps.Copy(paths, after.Files)
	out := []string{}
	for path := range paths {
		if before.Files[path] != after.Files[path] {
			out = append(out, path)
		}
	}
	slices.Sort(out)
	// Remove boot links before uninstalling and install them last on restore.
	if after.Phase == "installed" {
		for _, link := range []string{startLink, stopLink} {
			if i := slices.Index(out, link); i >= 0 {
				out = append(slices.Delete(out, i, i+1), link)
			}
		}
	}
	return out
}

func backup(r tree, before state) error {
	for path, e := range before.Files {
		actual, b, err := inspect(r, path, maxImage)
		if err != nil || actual != e {
			return fmt.Errorf("backup conflict %s", path)
		}
		obj := objects + "/" + e.SHA256
		if _, err := r.Lstat(obj); os.IsNotExist(err) {
			if err := replace(r, obj, b, dataEntry(b, 0600), true); err != nil {
				return err
			}
		}
		if err := verifyEntry(r, obj, dataEntry(b, 0600)); err != nil {
			return err
		}
	}
	return nil
}
func restoreData(r tree, e entry) ([]byte, error) {
	meta, b, err := inspect(r, objects+"/"+e.SHA256, maxImage)
	if err != nil || meta.SHA256 != e.SHA256 || meta.Mode != 0600 || meta.UID != uint32(os.Geteuid()) {
		return nil, errors.New("backup missing or modified")
	}
	return b, nil
}

func ensureDirs(r tree, s state) error {
	for _, d := range []string{app, app + "/dist", app + "/dist/assets"} {
		for p := range s.Files {
			if strings.HasPrefix(p, d+"/") {
				if err := mkdirPrivate(r, d); err != nil {
					return err
				}
				break
			}
		}
	}
	return nil
}
func pruneDirs(r tree, s state) error {
	for _, d := range []string{app + "/dist/assets", app + "/dist", app} {
		wanted := false
		for p := range s.Files {
			if strings.HasPrefix(p, d+"/") {
				wanted = true
				break
			}
		}
		if wanted {
			continue
		}
		f, err := r.Lstat(d)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !f.IsDir() {
			return errors.New("conflicting directory")
		}
		if err := r.Remove(d); err != nil {
			return err
		} // empty only
		if err := fsyncDir(r, filepath.Dir(d)); err != nil {
			return err
		}
	}
	return nil
}

// Resumed recovery tolerates either complete version of each changed path.
// Any third state (including different owner or mode) stops the transaction.
func transition(r tree, from, to state, release map[string][]byte, hooks hooks) error {
	if err := ensureDirs(r, to); err != nil {
		return err
	}
	for _, p := range changed(from, to) {
		old, next := from.Files[p], to.Files[p]
		if err := verifyEntry(r, p, old); err != nil {
			if release == nil && verifyEntry(r, p, next) == nil {
				continue
			}
			return err
		}
		if next == (entry{}) {
			if err := r.Remove(p); err != nil {
				return err
			}
			if err := fsyncDir(r, filepath.Dir(p)); err != nil {
				return err
			}
		} else {
			b, ok := release[p]
			if !ok {
				var err error
				b, err = restoreData(r, next)
				if err != nil {
					return err
				}
			}
			if sum(b) != next.SHA256 {
				return errors.New("target digest mismatch")
			}
			if err := verifyEntry(r, p, old); err != nil {
				return err
			}
			if err := replace(r, p, b, next, old == (entry{})); err != nil {
				return err
			}
		}
		if hooks.afterFile != nil {
			if err := hooks.afterFile(p); err != nil {
				return err
			}
		}
	}
	if err := pruneDirs(r, to); err != nil {
		return err
	}
	if hooks.beforeVerify != nil {
		if err := hooks.beforeVerify(); err != nil {
			return err
		}
	}
	return validateTree(r, to)
}

func clearPending(r tree) error {
	if err := r.Remove(pending); err != nil {
		return err
	}
	return fsyncDir(r, ledger)
}

func recoverTransaction(r tree, s state) error {
	tx, err := readTx(r, pending)
	if err != nil {
		return err
	}
	switch s.Revision {
	case tx.After.Revision:
		if err := validateTree(r, tx.After); err != nil {
			return err
		}
	case tx.Before.Revision:
		if err := transition(r, tx.After, tx.Before, nil, hooks{}); err != nil {
			return err
		}
	default:
		return errors.New("pending revision mismatch")
	}
	return clearPending(r)
}

func transact(r tree, tx transaction, release map[string][]byte, hooks hooks) error {
	if err := tx.After.validate(); err != nil {
		return err
	}
	for _, d := range []string{ledger, objects} {
		if err := mkdirPrivate(r, d); err != nil {
			return err
		}
	}
	// Record provenance before publishing any backup object. If interrupted
	// before pending, a later transaction can still identify these objects
	// even if the stopped database has changed in the meantime.
	if err := writeJSON(r, ledger+"/"+tx.After.Revision+".json", tx, true); err != nil {
		return err
	}
	if err := backup(r, tx.Before); err != nil {
		return err
	}
	if hooks.afterBackup != nil {
		if err := hooks.afterBackup(); err != nil {
			return err
		}
	}
	if err := writeJSON(r, pending, tx, true); err != nil {
		return err
	}
	if err := transition(r, tx.Before, tx.After, release, hooks); err != nil {
		recovered := recoverTransaction(r, tx.Before)
		if recovered != nil {
			return errors.Join(err, fmt.Errorf("pending manual recovery: %w", recovered))
		}
		return fmt.Errorf("change rolled back: %w", err)
	}
	// The state file is the commit point. On an ambiguous sync failure recover
	// reads its revision again before deciding which version to keep.
	if err := writeJSON(r, current, tx.After, false); err != nil {
		return err
	}
	return clearPending(r)
}

// Reject even untracked files under the application before removal. No
// recursive deletes, wildcards, or adoption of unrelated paths.
func validateTree(r tree, s state) error {
	for p, e := range s.Files {
		if err := verifyEntry(r, p, e); err != nil {
			return err
		}
	}
	for _, p := range serviceFiles {
		if s.Manual {
			break
		}
		if _, ok := s.Files[p]; !ok {
			if err := verifyEntry(r, p, entry{}); err != nil {
				return err
			}
		}
	}
	if s.Phase == "clean" {
		if _, err := r.Lstat(app); !os.IsNotExist(err) {
			return errors.New("application directory conflict")
		}
		return nil
	}
	return fs.WalkDir(r.FS(), app, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (p == app || p == app+"/dist" || p == app+"/dist/assets") {
			fi, err := d.Info()
			if err != nil || fi.Mode().Perm() != 0700 {
				return errors.New("non-private application directory")
			}
			return nil
		}
		if _, ok := s.Files[p]; !ok {
			return errors.New("untracked application file; preserve and review")
		}
		return nil
	})
}
