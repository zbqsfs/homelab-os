package lifecycle

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// CheckIdleGroup rejects nested cgroups and both requested and effective
// freezes. Joining a frozen group would stall startup before the trial timer.
func CheckIdleGroup(dir string) error {
	return checkIdleGroup(dir, true)
}

// A stopped installation can still be withdrawn from an empty frozen group.
func checkIdleGroup(dir string, requireThawed bool) error {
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
	seen := map[string]bool{"populated": false}
	if requireThawed {
		seen["frozen"] = false
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		key, value, _ := strings.Cut(line, " ")
		if duplicate, required := seen[key]; required {
			if duplicate || value != "0" {
				return errors.New("resource group populated, frozen or status ambiguous")
			}
			seen[key] = true
		}
	}
	if !seen["populated"] || requireThawed && !seen["frozen"] {
		return errors.New("incomplete resource group status")
	}
	if requireThawed {
		request, err := os.ReadFile(filepath.Join(dir, "cgroup.freeze"))
		if err != nil || strings.TrimSpace(string(request)) != "0" {
			return errors.New("resource group freeze pending or unknown")
		}
	}
	return nil
}

func validLaunchDir(dir, mode string) bool {
	return mode == "observe" && dir == "/"+app || mode == "probe" && dir != "/"+app
}

// CheckLaunch is called under the same exclusive volume lock as live-disable.
// An executable already mapped at the time of disable must not resume startup.
// Standalone profiles (e.g. a dedicated probe) use a separate private directory.
func CheckLaunch(mount, dir, device, mode string) error {
	if !validLaunchDir(dir, mode) {
		return errors.New("observe requires the installed directory and probe requires a separate directory")
	}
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
