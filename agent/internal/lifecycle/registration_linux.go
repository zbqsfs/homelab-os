package lifecycle

import (
	"bytes"
	_ "embed"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

//go:embed homelab-observe.init.example
var bootScript string

const bootReceipt = ledger + "/boot-registration.json"

type registration struct {
	Version                   int
	Device, Revision, Release string
	Files                     map[string]entry
}

func bootFiles(device string, s state) (registration, map[string][]byte, error) {
	if s.Phase != "installed" || !s.Manual || !validID(s.Revision) || s.Files[binary].Mode != 0700 || !byUUID.MatchString(device) {
		return registration{}, nil, errors.New("boot registration requires verified manual installation and reviewed UUID")
	}
	src := strings.NewReplacer("@OBSERVER_SHA256@", s.Files[binary].SHA256, "@OBSERVER_UUID@", filepath.Base(device)).Replace(bootScript)
	b := []byte(src)
	link := dataEntry([]byte(target), 0777)
	link.Link = target
	return registration{1, device, s.Revision, s.Release, map[string]entry{initFile: dataEntry(b, 0700), stopLink: link, startLink: link}}, map[string][]byte{initFile: b, stopLink: []byte(target), startLink: []byte(target)}, nil
}

// Restrict system writes to one pinned init script and its two fixed links.
// A receipt on the locked volume precedes the first file and outlives the
// last, so interrupted registration or withdrawal can be re-planned.
func registerBoot(t volumeTree, r *Report, action, identity string, plan bool, o Options, h hooks) error {
	s, err := trialState(t, r, action, o)
	if err != nil {
		return err
	}
	receipt, data, err := bootFiles(r.Device, s)
	if err != nil {
		return err
	}
	host, err := os.OpenRoot(o.Root)
	if err != nil {
		return err
	}
	defer host.Close()
	for _, d := range []string{"etc", "etc/init.d", "etc/rc.d"} {
		info, err := host.Lstat(d)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return errors.New("untrusted init directory")
		}
	}
	rc, err := fs.ReadDir(host.FS(), "etc/rc.d")
	if err != nil {
		return err
	}
	for _, f := range rc {
		path := "etc/rc.d/" + f.Name()
		if path == startLink || path == stopLink {
			continue
		}
		if strings.HasSuffix(f.Name(), "homelab-observe") {
			return errors.New("foreign observer startup entry")
		}
		if f.Type()&fs.ModeSymlink != 0 {
			dest, e := host.Readlink(path)
			if e != nil || filepath.Base(dest) == "homelab-observe" {
				return errors.New("ambiguous startup link")
			}
		}
	}
	active := true
	f, _, err := inspect(t, bootReceipt, maxMetadata)
	if os.IsNotExist(err) {
		active = false
	} else if err != nil || f.Mode != 0600 || f.UID != uint32(os.Geteuid()) || f.SHA256 != digestOf(receipt) {
		return errors.New("unrecognized boot registration; inspect the original release")
	}
	r.BootRegistered = active
	enable := action == "register"
	if enable {
		// The service validates its own embedded template at start. Old
		// trial-only builds and mismatched tool/agent pairs cannot do so.
		meta, code, err := inspect(t, binary, maxImage)
		if err != nil || meta != s.Files[binary] || !bytes.Contains(code, []byte(bootScript)) {
			return errors.New("installed observer lacks the matching service template; use the paired release")
		}
	}
	order := []string{initFile, stopLink, startLink}
	if !enable {
		slices.Reverse(order)
	}
	var paths []string
	r.Scope = "offline boot registration rehearsal; no process actions"
	if o.Root == "/" {
		r.Scope = "explicit init registration only; no start or stop"
	}
	r.TargetPhase = s.Phase
	r.TargetRelease = s.Release
	if enable && !active {
		r.Changes = append(r.Changes, "record /"+bootReceipt)
	}
	for _, p := range order {
		actual, _, e := inspect(host, p, maxMetadata)
		exists := !os.IsNotExist(e)
		if exists && (!active || e != nil || actual != receipt.Files[p]) {
			return errors.New("foreign or changed service file: /" + p)
		}
		if exists != enable {
			paths = append(paths, p)
			verb := "remove"
			if enable {
				verb = "write"
			}
			r.Changes = append(r.Changes, verb+" /"+p)
		}
	}
	if !enable && active {
		r.Changes = append(r.Changes, "remove /"+bootReceipt)
	}
	r.PlanDigest = digestOf([]any{"observer-boot-v1", r.Scope, identity, action, s, receipt, active, paths})
	if plan {
		return nil
	}
	if r.PlanDigest != o.ConfirmPlan {
		return errors.New("boot registration changed; review again")
	}
	if enable && !active {
		if err := writeJSON(t, bootReceipt, receipt, true); err != nil {
			return err
		}
	}
	for _, p := range paths {
		if enable {
			if link := receipt.Files[p].Link; link != "" {
				if err := host.Symlink(link, p); err != nil {
					return err
				}
				if err := fsyncDir(host, filepath.Dir(p)); err != nil {
					return err
				}
			} else if err := replace(host, p, data[p], receipt.Files[p], true); err != nil {
				return err
			}
		} else {
			if err := verifyEntry(host, p, receipt.Files[p]); err != nil {
				return err
			}
			if err := host.Remove(p); err != nil {
				return err
			}
			if err := fsyncDir(host, filepath.Dir(p)); err != nil {
				return err
			}
		}
		if h.afterFile != nil {
			if err := h.afterFile(p); err != nil {
				return err
			}
		}
	}
	for p, e := range receipt.Files {
		if !enable {
			e = entry{}
		}
		if err := verifyEntry(host, p, e); err != nil {
			return err
		}
	}
	r.BootRegistered = enable
	if !enable && active {
		if err := verifyEntry(t, bootReceipt, f); err != nil {
			return err
		}
		if err := t.Remove(bootReceipt); err != nil {
			return err
		}
		return fsyncDir(t, ledger)
	}
	return nil
}

// CheckBootRegistration is called after CheckLaunch with the volume still
// locked. Even a stale procd process must not revive a withdrawn service.
func CheckBootRegistration(mount, device string) error {
	if mount != "/"+volume || !byUUID.MatchString(device) {
		return errors.New("unexpected boot volume")
	}
	host, err := os.OpenRoot("/")
	if err != nil {
		return err
	}
	defer host.Close()
	v, err := os.OpenRoot(mount)
	if err != nil {
		return err
	}
	defer v.Close()
	return checkRegistration(host, volumeTree{v, "/"}, device)
}

func checkRegistration(host *os.Root, t volumeTree, device string) error {
	for _, p := range []string{pending, purgeIntent} {
		if _, err := t.Lstat(p); !os.IsNotExist(err) {
			return errors.New("lifecycle operation in progress")
		}
	}
	s, err := readState(t)
	if err != nil {
		return err
	}
	receipt, _, err := bootFiles(device, s)
	if err != nil {
		return err
	}
	e, _, err := inspect(t, bootReceipt, maxMetadata)
	if err != nil || e.Mode != 0600 || e.UID != uint32(os.Geteuid()) || e.SHA256 != digestOf(receipt) {
		return errors.New("missing or untrusted boot registration")
	}
	for p, e := range receipt.Files {
		if err := verifyEntry(host, p, e); err != nil {
			return err
		}
	}
	return nil
}
