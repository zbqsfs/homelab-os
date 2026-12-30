package lifecycle

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// The intent lives beside both owned directories. An interruption at any
// unlink, including removal of the ledger itself, still leaves a reviewed
// inventory. Never traverse the rest of the data volume to find "leftovers".
const purgeIntent = volume + "/.homelab-cleanup.json"

type removal struct {
	Version          int
	FailedInstall    bool
	Device, Revision string
	Files            map[string]entry
}

func removable(path string) bool {
	if slices.Contains(privateFiles, path) || path == history || path == current || path == ledger+"/owner" {
		return true
	}
	if filepath.Dir(path) == objects {
		return digestRE.MatchString(filepath.Base(path))
	}
	if filepath.Dir(path) == ledger {
		id, ok := strings.CutSuffix(filepath.Base(path), ".json")
		return ok && validID(id) && id == strings.ToLower(id)
	}
	return false
}

func validRemoval(m removal, device string) bool {
	if m.Version != 1 || m.Device != device || !validID(m.Revision) || len(m.Files) > 8192 {
		return false
	}
	required := []string{ledger + "/owner"}
	if !m.FailedInstall {
		required = append(append(required, privateFiles...), current, ledger+"/"+m.Revision+".json")
	}
	if m.FailedInstall && m.Revision != digestOf(m.Files)[:32] {
		return false
	}
	for _, p := range required {
		if _, ok := m.Files[p]; !ok {
			return false
		}
	}
	for path, e := range m.Files {
		if m.FailedInstall && (filepath.Dir(path) != ledger || path == current) {
			return false
		}
		if !fs.ValidPath(path) || !removable(path) || e.Link != "" || e.Mode != 0600 || e.UID != uint32(os.Geteuid()) || e.Size < 0 || e.Size > maxImage || !digestRE.MatchString(e.SHA256) {
			return false
		}
		if filepath.Dir(path) == objects && e.SHA256 != filepath.Base(path) {
			return false
		}
	}
	return m.Files[ledger+"/owner"] == dataEntry(manualMarker(device), 0600)
}

// Accept only the private data and ledger of a stopped, retained manual
// installation. Every archived object must have a matching source transaction.
// During a resumed cleanup only the exact previously inventoried subset may remain.
func removalFiles(t volumeTree, m removal, resume bool) (map[string]entry, []string, error) {
	found := map[string]entry{}
	referenced := map[string]bool{}
	var dirs []string
	for _, top := range []string{app, ledger} {
		if _, e := t.Lstat(top); os.IsNotExist(e) && (resume || (m.FailedInstall && top == app)) {
			continue
		}
		err := fs.WalkDir(t.FS(), top, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if top == app && m.FailedInstall {
				return errors.New("unexpected files after failed initial install")
			}
			if d.IsDir() {
				info, err := d.Info()
				if err != nil || (p != app && p != ledger && p != objects) || info.Mode() != fs.ModeDir|0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
					return errors.New("unexpected directory in cleanup scope")
				}
				dirs = append(dirs, p)
				return nil
			}
			if !removable(p) || len(found) >= 8192 {
				return errors.New("unexpected file in cleanup scope")
			}
			e, _, err := inspect(t, p, maxImage)
			if err != nil || e.Mode != 0600 || e.UID != uint32(os.Geteuid()) || ((resume || filepath.Dir(p) == app) && m.Files[p] != e) {
				return errors.New("untrusted or modified cleanup entry")
			}
			if !resume && filepath.Dir(p) == ledger && p != current && strings.HasSuffix(p, ".json") {
				tx, err := readTx(t, p)
				if m.FailedInstall && (tx.Operation != "trial-install" || tx.Before.Revision != "" || tx.Before.Phase != "clean" || tx.After.Phase != "installed") {
					return errors.New("not a failed first installation")
				}
				if err != nil || !tx.Before.Manual || !tx.After.Manual || p != ledger+"/"+tx.After.Revision+".json" ||
					!slices.Contains([]string{"trial-install", "trial-upgrade", "trial-rollback", "trial-configure", "trial-disable", "trial-uninstall"}, tx.Operation) || digestOf(tx) != e.SHA256 {
					return errors.New("foreign transaction in ledger")
				}
				for _, f := range tx.Before.Files {
					referenced[f.SHA256] = true
				}
			}
			found[p] = e
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	if !resume {
		for path, e := range found {
			if filepath.Dir(path) == objects && !referenced[e.SHA256] {
				return nil, nil, errors.New("unreferenced backup; preserve for review")
			}
		}
	}
	slices.Sort(dirs)
	slices.Reverse(dirs)
	return found, dirs, nil
}

func purgeTrial(t volumeTree, r *Report, identity string, plan bool, o Options, h hooks) error {
	if plan && o.ConfirmPurge != "" {
		return errors.New("read-only plan does not take purge confirmation")
	}
	var m removal
	intent, b, err := inspect(t, purgeIntent, maxMetadata)
	resume := !os.IsNotExist(err)
	if resume {
		if err != nil || intent.UID != uint32(os.Geteuid()) || intent.Mode != 0600 || json.Unmarshal(b, &m) != nil || !validRemoval(m, r.Device) || digestOf(m) != intent.SHA256 {
			return errors.New("invalid cleanup inventory; preserve and review")
		}
		r.Phase, r.Revision, r.Pending = "purging", m.Revision, true
	} else {
		n := len(r.Retained)
		before, err := trialState(t, r, "purge", o)
		if err != nil {
			return err
		}
		r.Retained = r.Retained[:n]
		m = removal{Version: 1, Device: r.Device, Revision: before.Revision, Files: before.Files}
		switch before.Phase {
		case "clean":
			if before.Revision != "" {
				return errors.New("ambiguous empty installation")
			}
			if _, e := t.Lstat(ledger); os.IsNotExist(e) {
				if !plan {
					return errors.New("nothing to purge")
				}
				r.TargetPhase = "clean"
				return nil
			}
			// A failed first transaction has a verified owner and no
			// committed revision. Bind the confirmation to this inventory.
			m.FailedInstall = true
		case "retained":
		default:
			return errors.New("disable and uninstall with -keep-data first")
		}
	}
	files, dirs, err := removalFiles(t, m, resume)
	if err != nil {
		return err
	}
	if !resume {
		for p, e := range m.Files {
			if files[p] != e {
				return errors.New("private files changed during inventory")
			}
		}
		m.Files = files
		if m.FailedInstall {
			m.Revision = digestOf(files)[:32]
			r.Revision = m.Revision
			r.Phase = "failed-install"
		}
		if !validRemoval(m, r.Device) {
			return errors.New("invalid cleanup scope")
		}
		b, err = json.Marshal(m)
		if err != nil || len(b) > maxMetadata {
			return errors.New("oversized cleanup inventory")
		}
		intent = dataEntry(b, 0600)
	}
	r.TargetPhase = "clean"
	paths := slices.Sorted(maps.Keys(files))
	for _, p := range paths {
		r.Changes = append(r.Changes, "remove /"+p)
	}
	for _, d := range dirs {
		r.Changes = append(r.Changes, "remove empty /"+d)
	}
	r.Changes = append(r.Changes, "finish irreversible cleanup including private backups and audit")
	r.PlanDigest = digestOf([]any{"manual-purge-v1", r.Scope, identity, resume, m, files, dirs})
	if plan {
		return nil
	}
	if o.ConfirmPurge != m.Revision || o.ConfirmPlan != r.PlanDigest {
		return errors.New("purge requires reviewed plan and retained -confirm-purge revision")
	}
	if !resume {
		// Atomic publication at the root of the already locked, pinned volume.
		if err := replace(t.root, filepath.Base(purgeIntent), b, intent, true); err != nil {
			return err
		}
	}
	r.Pending = true
	r.Phase = "purging"
	for _, p := range paths {
		if err := verifyEntry(t, p, files[p]); err != nil {
			return err
		}
		if err := t.Remove(p); err != nil {
			return err
		}
		if err := fsyncDir(t, filepath.Dir(p)); err != nil {
			return err
		}
		if h.afterFile != nil {
			if err := h.afterFile(p); err != nil {
				return err
			}
		}
	}
	for _, d := range dirs {
		info, err := t.Lstat(d)
		if err != nil || !info.IsDir() || info.Mode() != fs.ModeDir|0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return errors.New("cleanup directory changed")
		}
		if err := t.Remove(d); err != nil {
			return err
		}
		if err := fsyncDir(t, filepath.Dir(d)); err != nil {
			return err
		}
	}
	for _, d := range []string{app, ledger} {
		if _, err := t.Lstat(d); !os.IsNotExist(err) {
			return errors.New("unexpected cleanup residue")
		}
	}
	if err := verifyEntry(t, purgeIntent, intent); err != nil {
		return err
	}
	if err := t.Remove(purgeIntent); err != nil {
		return err
	}
	if err := fsyncDir(t, volume); err != nil {
		return err
	}
	r.Pending = false
	r.Phase, r.Revision, r.Release, r.HistoryHash = "clean", "", "", ""
	return nil
}
