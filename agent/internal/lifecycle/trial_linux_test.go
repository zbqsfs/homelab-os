package lifecycle

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func trialFixture(t *testing.T) (Options, hooks) {
	o, h := fixture(t)
	for _, dir := range []string{o.Config, filepath.Join(o.Root, volume), filepath.Join(o.Root, volume, "apps")} {
		must(t, os.Chmod(dir, 0700))
	}
	return o, h
}
func trialDo(t *testing.T, op string, o Options, h hooks) Report {
	t.Helper()
	r, e := trial("trial-"+op, "", o, h)
	if e != nil {
		t.Fatalf("%s %v %+v", op, e, r)
	}
	return r
}
func trialPlan(t *testing.T, action string, o Options, h hooks) Options {
	t.Helper()
	dry := o
	dry.PlanAction = action
	dry.ConfirmPlan = ""
	before := snapshot(t, o.Root)
	report := trialDo(t, "plan", dry, h)
	if snapshot(t, o.Root) != before || !digestRE.MatchString(report.PlanDigest) {
		t.Fatalf("invalid preflight %+v", report)
	}
	o.ConfirmPlan = report.PlanDigest
	return o
}
func trialReject(t *testing.T, action string, o Options, h hooks) {
	t.Helper()
	before := snapshot(t, o.Root)
	if _, e := trial("trial-"+action, "", o, h); e == nil || snapshot(t, o.Root) != before {
		t.Fatalf("expected zero-write rejection for %s", action)
	}
}

func TestManualTrialLifecycle(t *testing.T) {
	o, h := trialFixture(t)
	trialReject(t, "install", o, h)
	o = trialPlan(t, "install", o, h)
	cfg := get(t, o.Config, "site.json")
	put(t, o.Config, "site.json", append(cfg, ' '))
	trialReject(t, "install", o, h)
	put(t, o.Config, "site.json", cfg)
	installed := trialDo(t, "install", o, h)
	if installed.Phase != "installed" {
		t.Fatal(installed)
	}
	for _, p := range serviceFiles {
		if _, err := os.Lstat(filepath.Join(o.Root, p)); !os.IsNotExist(err) {
			t.Fatal("unexpected system entry")
		}
	}
	// A regular installer may never adopt manual state.
	blocked(t, "disable", o, h)
	o = Options{Root: o.Root, ValidateConfig: o.ValidateConfig}
	trialDo(t, "verify", o, h)
	no := o
	no.PlanAction = "uninstall"
	trialReject(t, "plan", no, h)
	disabled := trialPlan(t, "disable", o, h)
	original := get(t, o.Root, binary)
	put(t, o.Root, binary, []byte("external edit"))
	trialReject(t, "disable", disabled, h)
	put(t, o.Root, binary, original)
	trialDo(t, "disable", disabled, h)
	st, err := os.Stat(filepath.Join(o.Root, binary))
	must(t, err)
	if st.Mode().Perm() != 0600 {
		t.Fatal("binary still executable")
	}
	trialReject(t, "disable", disabled, h)
	remove := trialPlan(t, "uninstall", o, h)
	trialReject(t, "uninstall", remove, h)
	remove.KeepData = true
	trialDo(t, "uninstall", remove, h)
	retained := trialDo(t, "verify", o, h)
	if retained.Phase != "retained" {
		t.Fatal(retained)
	}
	if _, err := os.Stat(filepath.Join(o.Root, binary)); !os.IsNotExist(err) {
		t.Fatal("binary not removed")
	}
	if sum(get(t, o.Root, app+"/site.json")) != sum(cfg) {
		t.Fatal("data not retained")
	}
	for _, p := range serviceFiles {
		if _, err := os.Lstat(filepath.Join(o.Root, p)); !os.IsNotExist(err) {
			t.Fatal("unexpected system entry")
		}
	}
}

func TestManualTrialIsolation(t *testing.T) {
	for _, name := range []string{"volume-active", "not-private", "legacy", "wrong-config", "bad-profile", "pending", "symlink", "missing-device", "missing-delegation", "offline-ledger", "unknown-action"} {
		t.Run(name, func(t *testing.T) {
			o, h := trialFixture(t)
			o.PlanAction = "install"
			switch name {
			case "volume-active":
				f, e := os.Open(filepath.Join(o.Root, volume))
				must(t, e)
				defer f.Close()
				must(t, syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB))
			case "not-private":
				must(t, os.Chmod(filepath.Join(o.Root, volume, "apps"), 0755))
			case "legacy":
				put(t, o.Root, initFile, []byte("legacy"))
			case "wrong-config":
				put(t, o.Config, "observe.json", []byte(`{"mode":"control"}`))
			case "bad-profile":
				o.ValidateConfig = func(string) error { return errors.New("invalid client set") }
			case "pending":
				put(t, o.Root, "etc/homelab-safeops/pending.json", []byte("{}"))
			case "symlink":
				must(t, os.Symlink(t.TempDir(), filepath.Join(o.Root, ledger)))
			case "missing-device":
				put(t, o.Root, marker, []byte(`{"Version":1,"Offline":true}`))
			case "missing-delegation":
				var inv inventory
				must(t, json.Unmarshal(get(t, o.Root, marker), &inv))
				inv.Delegated = nil
				b, e := json.Marshal(inv)
				must(t, e)
				put(t, o.Root, marker, b)
			case "offline-ledger":
				other := o
				other.PlanAction = ""
				apply(t, "install", other, h)
			case "unknown-action":
				o.PlanAction = "unsupported"
			}
			trialReject(t, "plan", o, h)
		})
	}
}

func TestManualTrialRecovery(t *testing.T) {
	o, h := trialFixture(t)
	ok := trialPlan(t, "install", o, h)
	fail := h
	fail.afterFile = func(string) error { return errors.New("injected file failure") }
	if _, e := trial("trial-install", "", ok, fail); e == nil {
		t.Fatal("accepted partial release")
	}
	if _, e := os.Stat(filepath.Join(o.Root, app)); !os.IsNotExist(e) {
		t.Fatal("partial app after rollback")
	}
	ok = trialPlan(t, "install", o, h)
	func() {
		defer func() {
			if recover() != "interrupted" {
				t.Fatal("expected interruption")
			}
		}()
		fail.afterFile = func(string) error { panic("interrupted") }
		trial("trial-install", "", ok, fail)
	}()
	recoverOpts := Options{Root: o.Root, ValidateConfig: o.ValidateConfig}
	trialReject(t, "verify", recoverOpts, h)
	recovered := trialDo(t, "recover", trialPlan(t, "recover", recoverOpts, h), h)
	if recovered.Phase != "clean" || recovered.Pending {
		t.Fatal(recovered)
	}
	trialDo(t, "install", trialPlan(t, "install", o, h), h)
}
