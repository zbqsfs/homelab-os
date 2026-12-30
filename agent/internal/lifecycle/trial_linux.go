package lifecycle

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

var byUUID = regexp.MustCompile(`^/dev/disk/by-uuid/[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$`)

// These are the only actions which use the ordinary two-manifest journal.
// Purge has a separate intent and cannot be replayed by trial-recover.
func trialMutation(action string) bool {
	return slices.Contains([]string{"install", "upgrade", "rollback", "disable", "uninstall", "configure"}, action)
}

// Trial is separate from Run. An offline image flag can never select the
// live driver. Only explicit boot registration edits service files. No action starts a process.
func Trial(op, device string, o Options) (Report, error) {
	return trial(op, device, o, hooks{})
}
func trial(op, device string, o Options, h hooks) (Report, error) {
	var report Report
	live := strings.HasPrefix(op, "live-")
	if !live && !strings.HasPrefix(op, "trial-") {
		return report, errors.New("expected live- or trial- action")
	}
	_, action, _ := strings.Cut(op, "-")
	plan := action == "plan"
	if plan {
		action = o.PlanAction
	} else if o.PlanAction != "" {
		return report, errors.New("use -action only for plans")
	}
	boot := action == "register" || action == "unregister"
	if !boot && !trialMutation(action) && action != "recover" && action != "purge" && (plan || action != "verify") {
		return report, errors.New("unsupported trial action")
	}
	bundle := action == "install" || action == "upgrade"
	if o.HistorySHA256 != "" || o.ValidateConfig == nil ||
		(o.ConfirmRevision != "" && (action != "configure" || plan)) ||
		(o.ConfirmPurge != "" && (action != "purge" || plan)) ||
		(!bundle && (o.Bundle != "" || o.SHA256 != "")) ||
		(bundle && (o.Bundle == "" || !digestRE.MatchString(o.SHA256))) ||
		(o.Config != "" && action != "install" && action != "configure") ||
		(o.KeepData && action != "uninstall") {
		return report, errors.New("unexpected trial parameters")
	}
	if action == "configure" && (o.Config == "" || !plan && !validID(o.ConfirmRevision)) {
		return report, errors.New("configure requires -config and execution requires -confirm-revision")
	}
	if !plan && action == "uninstall" && !o.KeepData {
		return report, errors.New("trial uninstall requires -keep-data")
	}
	if plan || action == "verify" {
		if o.ConfirmPlan != "" {
			return report, errors.New("read-only operation cannot accept -confirm-plan")
		}
	} else if !digestRE.MatchString(o.ConfirmPlan) {
		return report, errors.New("confirm reviewed trial with -confirm-plan")
	}
	var err error
	if live {
		if o.Root != "/" || !byUUID.MatchString(device) {
			return report, errors.New("explicit -root / and reviewed /dev/disk/by-uuid/... required")
		}
		teardown := action == "unregister" || slices.Contains([]string{"disable", "uninstall", "recover", "purge"}, action)
		report, err = inspectHost(device, true, teardown, action)
		if err != nil {
			return report, err
		}
	} else {
		root, f, e := openImage(o.Root)
		if e != nil {
			return report, e
		}
		defer root.Close()
		defer f.Close()
		report.Scope = "isolated manual trial simulation; no host operations"
		if err := imageChecks(root, &report, action); err != nil {
			return report, err
		}
		for _, name := range serviceFiles {
			if (boot || action == "verify") && name != keepFile {
				continue
			}
			if err := verifyEntry(root, name, entry{}); err != nil {
				return report, err
			}
		}
		if device != "" && device != report.Device {
			return report, errors.New("device mismatch")
		}
	}
	if o.Config != "" {
		if err := privateDir(o.Config); err != nil {
			return report, err
		}
	}
	mount := filepath.Join(o.Root, volume)
	if err := privateDir(mount + "/apps"); err != nil {
		return report, err
	}
	vol, err := os.OpenRoot(mount)
	if err != nil {
		return report, err
	}
	defer vol.Close()
	lock, err := vol.Open(".")
	if err != nil {
		return report, err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return report, errors.New("trial volume is in use")
	}
	info, err := lock.Stat()
	if err != nil {
		return report, err
	}
	sys := info.Sys().(*syscall.Stat_t)
	if !trustedVolume(info) {
		return report, errors.New("untrusted volume ownership")
	}
	identity := fmt.Sprintf("%d:%d", sys.Dev, sys.Ino)
	if live {
		var dev syscall.Stat_t
		if syscall.Stat(device, &dev) != nil || sys.Dev != dev.Rdev {
			return report, errors.New("device changed before lock")
		}
		boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
		if err != nil {
			return report, err
		}
		identity += ":" + sum(boot)
	}
	t := volumeTree{vol, o.Root}
	if !boot && action != "verify" {
		if _, e := t.Lstat(bootReceipt); !os.IsNotExist(e) {
			return report, errors.New("remove reviewed boot registration first")
		}
	}
	if action == "purge" {
		err := purgeTrial(t, &report, identity, plan, o, h)
		return report, err
	}
	if _, err := t.Lstat(purgeIntent); !os.IsNotExist(err) {
		return report, errors.New("purge in progress; review the cleanup plan")
	}
	if boot {
		err := registerBoot(t, &report, action, identity, plan, o, h)
		return report, err
	}
	if err := trialLocked(t, &report, action, identity, plan, o, h); err != nil {
		return report, err
	}
	return report, nil
}

func privateDir(path string) error {
	resolved, err := filepath.EvalSymlinks(path)
	st, e := os.Lstat(path)
	if err != nil || !cleanAbsolute(path) || resolved != path || e != nil || !st.IsDir() || st.Mode().Perm() != 0700 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errors.New("expected owned, private directory (0700) with no symlink")
	}
	return nil
}

// Never trust a manifest from the offline installer or a detached record.
// An acknowledged on-disk history and legitimate logout are read afresh.
func trialState(t volumeTree, result *Report, op string, o Options) (state, error) {
	if d, err := t.Lstat(ledger); err == nil {
		owner := manualMarker(result.Device)
		if err := verifyEntry(t, ledger+"/owner", dataEntry(owner, 0600)); err != nil {
			return state{}, errors.New("foreign ledger, no trial ownership proof")
		}
		if !d.IsDir() || d.Mode().Perm() != 0700 || d.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return state{}, errors.New("untrusted lifecycle directory")
		}
		result.Retained = append(result.Retained, "/"+ledger+" (private backups and audit)")
	} else if !os.IsNotExist(err) {
		return state{}, err
	}
	s, err := readState(t)
	if err != nil {
		return s, err
	}
	if s.Revision == "" {
		s.Manual = true
	} else {
		if !s.Manual {
			return s, errors.New("refusing to adopt another installation")
		}
		tx, err := readTx(t, ledger+"/"+s.Revision+".json")
		if err != nil || digestOf(tx.After) != digestOf(s) {
			return s, errors.New("trial ledger discrepancy")
		}
	}
	result.Revision = s.Revision
	result.Phase = s.Phase
	result.Release = s.Release
	if _, err := t.Lstat(pending); !os.IsNotExist(err) {
		result.Pending = true
		if op != "recover" {
			return s, errors.New("unfinished trial transaction")
		}
		return s, nil
	}
	if op == "recover" {
		return s, errors.New("no pending transaction")
	}
	// Withdrawing startup never edits the database or runtime profile. The
	// committed state and separately pinned registration still have to match.
	if op == "unregister" {
		return s, nil
	}
	if err := syncLogout(t, &s); err != nil {
		return s, err
	}
	if err := checkHistory(t, &s, result, op, o); err != nil {
		return s, err
	}
	if err := validateTree(t, s); err != nil {
		return s, err
	}
	if s.Phase != "clean" {
		if _, err := configFiles(t, app, result.Device); err != nil {
			return s, err
		}
		if o.ValidateConfig(filepath.Join(o.Root, app)) != nil {
			return s, errors.New("invalid installed profile")
		}
	}
	return s, nil
}

func trialLocked(t volumeTree, result *Report, action, identity string, plan bool, o Options, h hooks) error {
	before, err := trialState(t, result, action, o)
	if err != nil {
		return err
	}
	if action == "verify" {
		if before.Phase == "clean" {
			return errors.New("no trial files to verify")
		}
		host, err := os.OpenRoot(o.Root)
		if err != nil {
			return err
		}
		defer host.Close()
		if _, err := t.Lstat(bootReceipt); !os.IsNotExist(err) {
			if err := checkRegistration(host, t, result.Device); err != nil {
				return err
			}
			result.BootRegistered = true
			return nil
		}
		for _, p := range []string{initFile, stopLink, startLink} {
			if err := verifyEntry(host, p, entry{}); err != nil {
				return err
			}
		}
		return nil
	}
	var next state
	var files map[string][]byte
	if action == "recover" {
		tx, err := readTx(t, pending)
		op, manual := strings.CutPrefix(tx.Operation, "trial-")
		if err != nil || !tx.Before.Manual || !tx.After.Manual || !manual || !trialMutation(op) {
			return errors.New("untrusted pending transaction")
		}
		original, err := readTx(t, ledger+"/"+tx.After.Revision+".json")
		if err != nil || digestOf(tx) != digestOf(original) {
			return errors.New("pending transaction mismatch")
		}
		identity += ":" + digestOf(tx)
		if before.Revision == tx.After.Revision {
			next = tx.After
		} else if before.Revision == tx.Before.Revision {
			before = tx.After
			next = tx.Before
		} else {
			return errors.New("pending revision mismatch")
		}
	} else {
		if action == "configure" && plan {
			o.ConfirmRevision = before.Revision
		}
		if action == "upgrade" && o.SHA256 == before.Release {
			return errors.New("release already installed; preserve existing rollback point")
		}
		if action == "uninstall" {
			if before.Phase != "disabled" && before.Phase != "retained" {
				return errors.New("disable the stopped trial before uninstall")
			}
			o.KeepData = true
		}
		if action == "disable" && before.Phase == "disabled" || action == "uninstall" && before.Phase == "retained" {
			next = before
		} else {
			next, files, err = prepare(t, before, action, o, result.Device, h)
			if err != nil {
				return err
			}
		}
	}
	if next.Phase == "retained" {
		result.Retained = append(result.Retained, "/"+app+" (private profile, authentication and history)")
	}
	result.TargetPhase = next.Phase
	result.TargetRelease = next.Release
	var bytes uint64
	for _, e := range before.Files {
		bytes += uint64(e.Size)
	}
	for _, name := range changed(before, next) {
		if !strings.HasPrefix(name, app+"/") {
			return errors.New("unexpected trial target")
		}
		op := "remove"
		if e, exists := next.Files[name]; exists {
			op = "write"
			bytes += uint64(e.Size)
		}
		result.Changes = append(result.Changes, op+" /"+name)
	}
	if action != "recover" && (bytes+8<<20 > result.FreeBytes || uint64(len(before.Files)+len(next.Files)+16) > result.FreeInodes) {
		return errors.New("insufficient trial backup capacity")
	}
	result.Changes = append(result.Changes, "preserve /"+ledger+" (private audit and backup)")
	// Do not bind the generated transaction nonce. Everything user-visible and
	// every byte to be written or replaced is pinned, including mutable history.
	targetState := next
	targetState.Revision = ""
	// A new upgrade points its rollback record at its own fresh nonce.
	// Only the intent is stable between preview and execution.
	if action == "upgrade" {
		targetState.Rollback = "this-upgrade"
	}
	result.PlanDigest = digestOf([]any{"manual-v1", result.Scope, identity, result.Device, action, before, targetState})
	if plan {
		return nil
	}
	if result.PlanDigest != o.ConfirmPlan {
		return errors.New("plan or target changed; inspect a new plan")
	}
	if action == "recover" {
		existing, err := readState(t)
		if err != nil {
			return err
		}
		if err := recoverTransaction(t, existing); err != nil {
			return err
		}
		result.Pending = false
	} else if next.Revision != before.Revision {
		if _, err := t.Lstat(ledger); os.IsNotExist(err) {
			if err := publishLedger(t, result.Device); err != nil {
				return err
			}
		}
		if err := transact(t, transaction{"trial-" + action, before, next}, files, h); err != nil {
			return err
		}
	}
	result.Phase = next.Phase
	result.Release = next.Release
	result.Revision = next.Revision
	return nil
}

func manualMarker(device string) []byte { return []byte("manual-v1 " + sum([]byte(device)) + "\n") }

// Publish the directory and proof together. A failure while preparing the
// marker cannot leave an ownerless ledger that blocks every future plan.
// The temporary name belongs only to this call. Never adopt an existing one.
func publishLedger(t volumeTree, device string) (err error) {
	parent, err := t.Open(volume)
	if err != nil {
		return err
	}
	defer parent.Close()
	tmp := ".hlctl-init-" + revision()
	if err := t.root.Mkdir(tmp, 0700); err != nil {
		return err
	}
	published := false
	defer func() {
		if !published {
			err = errors.Join(err, t.root.Remove(tmp))
		}
	}()
	scratch, err := t.root.OpenRoot(tmp)
	if err != nil {
		return err
	}
	defer scratch.Close()
	owner := manualMarker(device)
	meta := dataEntry(owner, 0600)
	if err := replace(scratch, "owner", owner, meta, true); err != nil {
		return err
	}
	fd := int(parent.Fd())
	if err := unix.Renameat2(fd, tmp, fd, filepath.Base(ledger), unix.RENAME_NOREPLACE); err != nil {
		if verifyEntry(scratch, "owner", meta) == nil {
			return errors.Join(err, scratch.Remove("owner"))
		}
		return err
	}
	published = true
	return parent.Sync()
}
