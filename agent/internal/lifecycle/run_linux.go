package lifecycle

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	_ "modernc.org/sqlite"
)

type Options struct {
	Root, Bundle, SHA256, Config, HistorySHA256, ConfirmPurge string
	KeepData                                                  bool
	PlanAction, ConfirmRevision, ConfirmPlan                  string
	// ValidateConfig is the observer's complete profile check. It must be pure.
	ValidateConfig func(string) error
}

type hooks struct {
	afterBackup  func() error
	afterFile    func(string) error
	beforeVerify func() error
	// A release loader is injectable only by in-package fault tests.
	bundle func(string) (string, map[string][]byte, error)
}

func openImage(path string) (*os.Root, *os.File, error) {
	fi, err := os.Lstat(path)
	real, resolveErr := filepath.EvalSymlinks(path)
	if !cleanAbsolute(path) || err != nil || resolveErr != nil || real != path || !fi.IsDir() ||
		fi.Mode().Perm() != 0700 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, nil, errors.New("expected private owned image directory (0700), never the live root")
	}
	// os.Root confines paths, not bind mounts; reject nested mounts separately.
	raw, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, nil, err
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		v := strings.Fields(line)
		if len(v) >= 5 && (v[4] == path || strings.HasPrefix(v[4], path+"/")) {
			return nil, nil, errors.New("mount under offline root")
		}
	}
	r, err := os.OpenRoot(path)
	if err != nil {
		return nil, nil, err
	}
	lock, err := r.Open(".")
	if err != nil {
		r.Close()
		return nil, nil, err
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		r.Close()
		return nil, nil, errors.New("another transaction is active")
	}
	return r, lock, nil
}

func checkDB(path string, changingRelease bool) error {
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return errors.New("cannot open history read-only")
	}
	defer db.Close()
	var result string
	if err = db.QueryRow("PRAGMA quick_check").Scan(&result); err != nil || result != "ok" {
		return errors.New("history integrity check failed")
	}
	// Never adopt an arbitrary database merely because its name matches.
	for _, query := range []string{"SELECT k,paused FROM settings LIMIT 0", "SELECT t,id,kind,before,after FROM events LIMIT 0", "SELECT t,u,d FROM traffic LIMIT 0"} {
		rows, err := db.Query(query)
		if err != nil {
			return errors.New("incompatible history schema")
		}
		if err := rows.Close(); err != nil {
			return errors.New("failed to close history read")
		}
	}
	if changingRelease {
		return checkReleaseSchema(db)
	}
	return nil
}

func checkHistory(r tree, s *state, report *Report, op string, o Options) error {
	if s.Phase == "clean" {
		return nil
	}
	e, b, err := inspect(r, history, maxImage)
	if os.IsNotExist(err) && s.Files[history] == (entry{}) {
		return nil
	}
	if err != nil || e.Mode != 0600 || e.UID != uint32(os.Geteuid()) || len(b) < 100 || string(b[:16]) != "SQLite format 3\x00" {
		return errors.New("history missing, not private or unsupported")
	}
	changingRelease := s.Manual && (op == "upgrade" || op == "rollback" || op == "install")
	if err := checkDB(filepath.Join(r.Name(), history), changingRelease); err != nil {
		return err
	}
	report.HistoryHash = e.SHA256
	// Manual transactions bind the current checkpoint into the reviewed plan.
	// The separate offline image driver instead requires a history digest.
	if !s.Manual && e != s.Files[history] && !slices.Contains([]string{"audit", "verify", "plan", "preflight"}, op) && o.HistorySHA256 != e.SHA256 {
		return errors.New("changed history: inspect with audit and acknowledge -history-sha256")
	}
	s.Files[history] = e
	return nil
}

func dropPreviousAssets(next *state) {
	for p := range next.Files {
		if strings.HasPrefix(p, app+"/dist/") {
			delete(next.Files, p)
		}
	}
}

func prepare(r tree, before state, op string, o Options, device string, h hooks) (state, map[string][]byte, error) {
	next := before
	next.Revision = revision()
	next.Files = maps.Clone(before.Files)
	next.Rollback = ""
	files := map[string][]byte{}
	fail := func(err error) (state, map[string][]byte, error) { return state{}, nil, err }
	switch op {
	case "install", "upgrade":
		if (op == "upgrade" && before.Phase != "installed") || (op == "install" && before.Phase != "clean" && before.Phase != "retained") {
			return fail(errors.New("wrong phase for installation or upgrade"))
		}
		load := loadBundle
		if h.bundle != nil {
			load = h.bundle
		}
		sha, release, err := load(o.Bundle)
		if err != nil {
			return fail(err)
		}
		if !digestRE.MatchString(sha) || o.SHA256 != sha {
			return fail(errors.New("untrusted or missing release digest"))
		}
		if before.Phase == "clean" {
			if err := loadPrivate(o, device, &next, files); err != nil {
				return fail(err)
			}
		} else if o.Config != "" {
			return fail(errors.New("existing installation retains its own profile"))
		}
		dropPreviousAssets(&next)
		maps.Copy(files, release)
		if !next.Manual {
			files[initFile] = []byte(strings.Replace(initTemplate, "@OBSERVER_SHA256@", sum(release[binary]), 1))
			files[keepFile] = []byte("/" + initFile + "\n/" + startLink + "\n/" + stopLink + "\n")
		}
		for p, b := range files {
			e := dataEntry(b, 0600)
			if p == initFile || p == binary {
				e.Mode = 0700
			}
			next.Files[p] = e
		}
		if !next.Manual {
			for _, p := range []string{startLink, stopLink} {
				files[p] = []byte(target)
				e := dataEntry(files[p], 0777)
				e.Link = target
				next.Files[p] = e
			}
		}
		next.Release = sha
		next.Phase = "installed"
		if op == "upgrade" {
			next.Rollback = next.Revision
		}
	case "configure":
		if before.Phase != "retained" || before.Revision != o.ConfirmRevision {
			return fail(errors.New("configure requires retained data and -confirm-revision"))
		}
		if err := loadPrivate(o, device, &next, files); err != nil {
			return fail(err)
		}
		if before.Manual && before.AuthBase != next.AuthBase {
			if err := checkAuthRotation(r, before, next, files[app+"/auth.json"]); err != nil {
				return fail(err)
			}
		}
	case "rollback":
		if !validID(before.Rollback) {
			return fail(errors.New("no available prior upgrade"))
		}
		tx, err := readTx(r, ledger+"/"+before.Rollback+".json")
		if err != nil {
			return fail(err)
		}
		if before.Manual {
			if err := checkTrialRollback(r, tx, before); err != nil {
				return fail(err)
			}
			// Restore only release-owned files. Keep every byte of the current
			// validated checkpoint, login state and private site configuration.
			next.Files = maps.Clone(before.Files)
			for p := range next.Files {
				if releasePath(p) {
					delete(next.Files, p)
				}
			}
			for p, e := range tx.Before.Files {
				if releasePath(p) {
					next.Files[p] = e
				}
			}
		} else {
			// Keep all subsequent session revocations across a binary rollback.
			tx.Before.Files[app+"/auth.json"] = before.Files[app+"/auth.json"]
			tx.After.Files[app+"/auth.json"] = before.Files[app+"/auth.json"]
			if tx.Operation != "upgrade" || tx.After.Revision != before.Revision || !maps.Equal(tx.After.Files, before.Files) {
				return fail(errors.New("release, configuration or database changed since upgrade; manual review required"))
			}
			next.Files = tx.Before.Files
		}
		next.Phase = tx.Before.Phase
		next.Release = tx.Before.Release
		for p, e := range next.Files {
			if before.Files[p] == e {
				continue
			}
			b, err := restoreData(r, e)
			if err != nil {
				return fail(err)
			}
			files[p] = b
		}
	case "disable":
		if before.Phase != "installed" {
			return fail(errors.New("observer not installed"))
		}
		delete(next.Files, startLink)
		delete(next.Files, stopLink)
		if next.Manual {
			meta, b, err := inspect(r, binary, maxImage)
			if err != nil || meta != before.Files[binary] {
				return fail(errors.New("binary changed before disable"))
			}
			files[binary] = b
			next.Files[binary] = dataEntry(b, 0600)
		}
		next.Phase = "disabled"
	case "uninstall":
		if !o.KeepData {
			return fail(errors.New("uninstall requires -keep-data"))
		}
		for p := range next.Files {
			if !slices.Contains(privateFiles, p) && p != history {
				delete(next.Files, p)
			}
		}
		next.Phase = "retained"
	case "purge":
		if before.Phase != "retained" || o.ConfirmPurge != before.Revision {
			return fail(errors.New("uninstall with -keep-data first; confirm the audited revision with -confirm-purge"))
		}
		next.Files = map[string]entry{}
		next.Phase = "clean"
		next.Release = ""
		next.AuthBase = ""
		next.SessionVersion = 0
	default:
		return fail(errors.New("unsupported operation"))
	}
	return next, files, next.validate()
}

func Run(op string, o Options) (Report, error) { return run(op, o, hooks{}) }

func run(op string, o Options, h hooks) (Report, error) {
	result := Report{Scope: "offline image; no process, network, device or boot actions"}
	r, lock, err := openImage(o.Root)
	if err != nil {
		return result, err
	}
	defer lock.Close()
	defer r.Close()
	if err := imageChecks(r, &result, op); err != nil {
		return result, err
	}
	if d, err := r.Lstat(ledger); err == nil {
		if !d.IsDir() || d.Mode().Perm() != 0700 || d.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return result, errors.New("untrusted ledger")
		}
		result.Retained = []string{"/" + ledger + " (private audit and rollback material; rotate credentials)"}
	} else if !os.IsNotExist(err) {
		return result, err
	}
	s, err := readState(r)
	if err != nil {
		return result, err
	}
	if s.Manual {
		return result, errors.New("manual trial requires trial-specific commands")
	}
	result.Revision = s.Revision
	result.Phase = s.Phase
	result.Release = s.Release
	if _, err := r.Lstat(pending); !os.IsNotExist(err) {
		result.Pending = true
		if op != "recover" {
			return result, errors.New("unresolved transaction: inspect and run recover")
		}
		tx, readErr := readTx(r, pending)
		if readErr != nil || tx.Before.Manual || tx.After.Manual {
			return result, errors.New("unrecognized offline transaction")
		}
		if err := recoverTransaction(r, s); err != nil {
			return result, err
		}
		result.Pending = false
		return result, nil
	}
	if op == "recover" {
		return result, nil
	}
	if err := syncLogout(r, &s); err != nil {
		return result, err
	}
	if err := checkHistory(r, &s, &result, op, o); err != nil {
		return result, err
	}
	if err := validateTree(r, s); err != nil {
		result.block(err)
		return result, err
	}
	if s.Phase != "clean" {
		if _, err := configFiles(r, app, result.Device); err != nil {
			return result, err
		}
		if o.ValidateConfig == nil || o.ValidateConfig(filepath.Join(o.Root, app)) != nil {
			return result, errors.New("invalid observer profile")
		}
	}
	if s.Phase == "retained" {
		result.Retained = append(result.Retained, "/"+app+" (private profile, authentication, history)")
	}
	if !slices.Contains([]string{"preflight", "plan"}, op) && o.PlanAction != "" {
		return result, errors.New("-action only applies to plan and preflight")
	}
	if op == "audit" {
		return result, nil
	}
	if op == "verify" {
		if s.Phase != "installed" {
			return result, errors.New("no enabled release")
		}
		return result, nil
	}
	if op == "purge" && s.Phase == "clean" || op == "uninstall" && o.KeepData && (s.Phase == "retained" || s.Phase == "clean") || op == "disable" && s.Phase == "disabled" {
		return result, nil
	}
	plan := op == "preflight" || op == "plan"
	if plan {
		op = o.PlanAction
		if op == "" {
			op = "install"
			if s.Phase == "installed" {
				op = "upgrade"
			}
		}
		if op == "configure" {
			o.ConfirmRevision = s.Revision
		}
		if op == "purge" {
			o.ConfirmPurge = s.Revision
		}
		if op == "uninstall" {
			o.KeepData = true
		}
	}
	next, files, err := prepare(r, s, op, o, result.Device, h)
	if err != nil {
		return result, err
	}
	var bytes uint64
	for _, e := range s.Files {
		bytes += uint64(e.Size)
	}
	for _, p := range changed(s, next) {
		verb := "create"
		if _, ok := s.Files[p]; ok {
			verb = "replace"
		}
		if e, ok := next.Files[p]; ok {
			bytes += uint64(e.Size)
		} else {
			verb = "remove"
		}
		result.Changes = append(result.Changes, fmt.Sprintf("%s /%s", verb, p))
	}
	result.Changes = append(result.Changes, "journal and preserve private backup /"+ledger)
	if bytes+(8<<20) > result.FreeBytes || uint64(len(next.Files)+len(s.Files)+16) > result.FreeInodes {
		return result, errors.New("insufficient image backup capacity")
	}
	if plan {
		result.TargetPhase = next.Phase
		result.TargetRelease = next.Release
		return result, nil
	}
	if err := transact(r, transaction{op, s, next}, files, h); err != nil {
		return result, err
	}
	result.Revision = next.Revision
	result.Phase = next.Phase
	result.Release = next.Release
	result.Retained = []string{"/" + ledger + " (private audit and rollback material; rotate credentials)"}
	if next.Phase == "retained" {
		result.Retained = append(result.Retained, "/"+app+" (private profile, authentication, history)")
	}
	return result, nil
}

func loadPrivate(o Options, device string, next *state, files map[string][]byte) error {
	cfg, err := os.OpenRoot(o.Config)
	if err != nil {
		return err
	}
	defer cfg.Close()
	private, err := configFiles(cfg, ".", device)
	if err != nil {
		return err
	}
	if o.ValidateConfig == nil || o.ValidateConfig(o.Config) != nil {
		return errors.New("invalid site or observer profile")
	}
	for path, b := range private {
		if err := verifyEntry(cfg, filepath.Base(path), dataEntry(b, 0600)); err != nil {
			return err
		}
	}
	base, n, err := authStamp(private[app+"/auth.json"])
	if err != nil {
		return err
	}
	if base == next.AuthBase && n < next.SessionVersion {
		return errors.New("session downgrade")
	}
	next.AuthBase = base
	next.SessionVersion = n
	for path, b := range private {
		next.Files[path] = dataEntry(b, 0600)
	}
	maps.Copy(files, private)
	return nil
}
