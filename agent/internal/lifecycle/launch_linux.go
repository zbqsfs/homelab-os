package lifecycle

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// CheckIdleGroup rejects nested cgroups even when cgroup.procs is empty.
// Limits on the parent would otherwise also apply to unrelated descendants.
func CheckIdleGroup(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return errors.New("expected an existing resource group")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, item := range entries {
		if item.IsDir() || item.Type()&os.ModeSymlink != 0 {
			return errors.New("nested resource group or unexpected link")
		}
	}
	members, err := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	if err != nil || len(members) != 0 {
		return errors.New("occupied or unreadable resource group")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "cgroup.events"))
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		if line == "populated 0" {
			return nil
		}
	}
	return errors.New("resource group is populated or unknown")
}

// CheckLaunch is called under the same exclusive volume lock as live-disable.
// An executable already mapped at the time of disable must not resume startup.
// Standalone profiles (e.g. a dedicated probe) use a separate private directory.
func CheckLaunch(mount, dir, device string) error {
	running, err := os.Stat("/proc/self/exe")
	if err != nil {
		return err
	}
	if dir != "/"+app {
		if err := privateDir(dir); err != nil {
			return err
		}
		return matchExecutable(filepath.Join(dir, "homelab-observe"), running)
	}
	if mount != "/"+volume {
		return errors.New("unexpected installation volume")
	}
	root, err := os.OpenRoot(mount)
	if err != nil {
		return err
	}
	defer root.Close()
	return checkInstalled(volumeTree{root, "/"}, device, running)
}

func matchExecutable(path string, running os.FileInfo) error {
	current, err := os.Lstat(path)
	if err != nil || !current.Mode().IsRegular() || current.Mode().Perm() != 0700 || !os.SameFile(current, running) {
		return errors.New("observer executable disabled or replaced")
	}
	return nil
}

func checkInstalled(t volumeTree, device string, running os.FileInfo) error {
	if err := matchExecutable(filepath.Join(t.base, binary), running); err != nil {
		return err
	}
	if _, err := t.Lstat(pending); !os.IsNotExist(err) {
		return errors.New("lifecycle transaction pending")
	}
	s, err := readState(t)
	if err != nil || s.Phase != "installed" {
		return errors.New("observer is not installed")
	}
	if s.Manual {
		if err := verifyEntry(t, ledger+"/owner", dataEntry(manualMarker(device), 0600)); err != nil {
			return err
		}
	}
	tx, err := readTx(t, ledger+"/"+s.Revision+".json")
	if err != nil || digestOf(tx.After) != digestOf(s) {
		return errors.New("unverified installation revision")
	}
	if err := syncLogout(t, &s); err != nil {
		return err
	}
	for name, expected := range s.Files {
		if name != history && strings.HasPrefix(name, app+"/") {
			if err := verifyEntry(t, name, expected); err != nil {
				return err
			}
		}
	}
	return nil
}
