package lifecycle

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func retainedFixture(t *testing.T) (Options, hooks, string, string) {
	t.Helper()
	o, h := trialFixture(t)
	put(t, o.Root, volume+"/apps/not-owned", []byte("unchanged"))
	orig := snapshot(t, o.Root)
	trialDo(t, "install", trialPlan(t, "install", o, h), h)
	a := Options{Root: o.Root, ValidateConfig: o.ValidateConfig}
	trialDo(t, "disable", trialPlan(t, "disable", a, h), h)
	u := trialPlan(t, "uninstall", a, h)
	u.KeepData = true
	r := trialDo(t, "uninstall", u, h)
	if r.Phase != "retained" {
		t.Fatal(r)
	}
	return a, h, r.Revision, orig
}

func TestPurgeInventory(t *testing.T) {
	a, h, rev, orig := retainedFixture(t)
	o := trialPlan(t, "purge", a, h)
	trialReject(t, "purge", o, h)
	o.ConfirmPurge = revision()
	trialReject(t, "purge", o, h)
	o.ConfirmPurge = rev
	r := trialDo(t, "purge", o, h)
	if r.Phase != "clean" || r.Pending || len(r.Retained) != 0 || snapshot(t, a.Root) != orig {
		t.Fatal("cleanup did not restore initial inventory")
	}
	trialReject(t, "purge", o, h)
	a.PlanAction = "purge"
	r = trialDo(t, "plan", a, h)
	if len(r.Changes) != 0 || r.Phase != "clean" {
		t.Fatal("unexpected clean plan")
	}
}

func TestPurgeConflicts(t *testing.T) {
	for _, what := range []string{"untracked", "untracked-archive", "sidecar", "foreign-backup", "symlink", "hardlink", "foreign-journal", "changed", "intent", "folder", "transaction"} {
		t.Run(what, func(t *testing.T) {
			a, h, rev, _ := retainedFixture(t)
			o := trialPlan(t, "purge", a, h)
			o.ConfirmPurge = rev
			switch what {
			case "untracked":
				put(t, a.Root, app+"/extra", []byte("extra"))
			case "untracked-archive":
				put(t, a.Root, ledger+"/extra", []byte("extra"))
			case "sidecar":
				put(t, a.Root, history+"-wal", []byte("unclean"))
			case "foreign-backup":
				put(t, a.Root, objects+"/"+sum([]byte("not-ours")), []byte("not-ours"))
			case "symlink":
				must(t, os.Symlink(t.TempDir(), filepath.Join(a.Root, ledger+"/extra")))
			case "hardlink":
				must(t, os.Link(filepath.Join(a.Root, current), filepath.Join(a.Root, volume, "other")))
			case "foreign-journal":
				put(t, a.Root, ledger+"/"+revision()+".json", []byte("{}"))
			case "changed":
				put(t, a.Root, privateFiles[0], append(get(t, a.Root, privateFiles[0]), ' '))
			case "intent":
				put(t, a.Root, purgeIntent, []byte("{}"))
			case "folder":
				must(t, os.Mkdir(filepath.Join(a.Root, app, "unmanaged"), 0700))
			case "transaction":
				put(t, a.Root, pending, []byte("{}"))
			}
			trialReject(t, "purge", o, h)
		})
	}
}

func TestPurgeResume(t *testing.T) {
	for _, which := range []string{"early", "archives", "manifest", "owner"} {
		t.Run(which, func(t *testing.T) {
			a, h, rev, orig := retainedFixture(t)
			o := trialPlan(t, "purge", a, h)
			o.ConfirmPurge = rev
			fail := h
			fail.afterFile = func(p string) error {
				if which == "early" || which == "archives" && filepath.Dir(p) == objects || which == "manifest" && p == current || which == "owner" && p == ledger+"/owner" {
					return errors.New("injected cleanup interruption")
				}
				return nil
			}
			r, err := trial("trial-purge", "", o, fail)
			if err == nil || !r.Pending {
				t.Fatal("interruption not reported")
			}
			trialReject(t, "verify", a, h)
			trialReject(t, "purge", o, h)
			b := trialPlan(t, "purge", a, h)
			b.ConfirmPurge = rev
			path := filepath.Join(a.Root, ledger, "foreign")
			must(t, os.WriteFile(path, []byte("unowned"), 0600))
			trialReject(t, "purge", b, h)
			must(t, os.Remove(path))
			trialDo(t, "purge", b, h)
			if snapshot(t, a.Root) != orig {
				t.Fatal("residual files")
			}
		})
	}
}

const bootFixtureUUID = "12345678-1234-4234-8234-123456789abc"

func bootFixture(t *testing.T) (Options, hooks, string) {
	o, h := trialFixture(t)
	bundle := h.bundle
	h.bundle = func(name string) (string, map[string][]byte, error) {
		sum, b, e := bundle(name)
		b[binary] = append(b[binary], []byte(bootScript)...)
		return sum, b, e
	}
	for _, item := range []struct{ dir, file string }{{o.Root, marker}, {o.Config, "site.json"}} {
		b := bytes.ReplaceAll(get(t, item.dir, item.file), []byte("REPLACE-WITH-VERIFIED-ID"), []byte(bootFixtureUUID))
		put(t, item.dir, item.file, b)
	}
	trialDo(t, "install", trialPlan(t, "install", o, h), h)
	return Options{Root: o.Root, ValidateConfig: o.ValidateConfig}, h, snapshot(t, o.Root)
}
func bootValid(t *testing.T, o Options) bool {
	host, err := os.OpenRoot(o.Root)
	must(t, err)
	defer host.Close()
	vol, err := os.OpenRoot(filepath.Join(o.Root, volume))
	must(t, err)
	defer vol.Close()
	return checkRegistration(host, volumeTree{vol, o.Root}, "/dev/disk/by-uuid/"+bootFixtureUUID) == nil
}
func TestBootRegistration(t *testing.T) {
	o, h, before := bootFixture(t)
	if bootValid(t, o) {
		t.Fatal("unregistered service")
	}
	trialDo(t, "register", trialPlan(t, "register", o, h), h)
	if !bootValid(t, o) {
		t.Fatal("missing complete registration")
	}
	if bytes.Contains(get(t, o.Root, initFile), []byte("@OBSERVER_")) {
		t.Fatal("unsubstituted")
	}
	after := snapshot(t, o.Root)
	trialDo(t, "register", trialPlan(t, "register", o, h), h)
	if snapshot(t, o.Root) != after {
		t.Fatal("non-idempotent")
	}
	if !trialDo(t, "verify", o, h).BootRegistered {
		t.Fatal("registered verification")
	}
	u := trialPlan(t, "unregister", o, h)
	b := get(t, o.Root, initFile)
	put(t, o.Root, initFile, []byte("externally modified"))
	if bootValid(t, o) {
		t.Fatal("adopted modified init")
	}
	trialReject(t, "unregister", u, h)
	put(t, o.Root, initFile, b)
	must(t, os.Chmod(filepath.Join(o.Root, initFile), 0700))
	trialDo(t, "unregister", u, h)
	if bootValid(t, o) || snapshot(t, o.Root) != before {
		t.Fatal("leftover boot files")
	}
	trialDo(t, "unregister", trialPlan(t, "unregister", o, h), h)
}
func TestBootRecovery(t *testing.T) {
	for _, phase := range []string{"register", "unregister"} {
		t.Run(phase, func(t *testing.T) {
			o, h, before := bootFixture(t)
			if phase == "unregister" {
				trialDo(t, "register", trialPlan(t, "register", o, h), h)
			}
			a := trialPlan(t, phase, o, h)
			fail := h
			fail.afterFile = func(string) error { return errors.New("interrupted") }
			if _, e := trial("trial-"+phase, "", a, fail); e == nil || bootValid(t, o) {
				t.Fatal("accepted partial receipt")
			}
			trialReject(t, phase, a, h)
			trialDo(t, "unregister", trialPlan(t, "unregister", o, h), h)
			if snapshot(t, o.Root) != before {
				t.Fatal("failed to withdraw incomplete registration")
			}
			put(t, o.Root, initFile, []byte("foreign"))
			o.PlanAction = "register"
			trialReject(t, "plan", o, h)
			o.PlanAction = "unregister"
			trialReject(t, "plan", o, h)
		})
	}
}

func TestWithdrawWithUnhealthyHistory(t *testing.T) {
	o, h, _ := bootFixture(t)
	trialDo(t, "register", trialPlan(t, "register", o, h), h)
	put(t, o.Root, history, []byte("damaged"))
	put(t, o.Root, history+"-wal", []byte("unclean"))
	trialReject(t, "verify", o, h)
	trialDo(t, "unregister", trialPlan(t, "unregister", o, h), h)
	if bootValid(t, o) || string(get(t, o.Root, history)) != "damaged" || string(get(t, o.Root, history+"-wal")) != "unclean" {
		t.Fatal("touched application state while revoking boot")
	}
	o.PlanAction = "disable"
	trialReject(t, "plan", o, h)
}

func TestPurgeInitialFailure(t *testing.T) {
	o, h := trialFixture(t)
	before := snapshot(t, o.Root)
	a := trialPlan(t, "install", o, h)
	fail := h
	fail.afterFile = func(string) error { return errors.New("fail initial write") }
	if _, err := trial("trial-install", "", a, fail); err == nil {
		t.Fatal("expected failure")
	}
	b := Options{Root: o.Root, PlanAction: "purge", ValidateConfig: o.ValidateConfig}
	plan := trialDo(t, "plan", b, h)
	if plan.Phase != "failed-install" || !validID(plan.Revision) {
		t.Fatal("no confirmation for leftover journal")
	}
	b.PlanAction = ""
	b.ConfirmPurge = plan.Revision
	b.ConfirmPlan = plan.PlanDigest
	trialDo(t, "purge", b, h)
	if snapshot(t, o.Root) != before {
		t.Fatal("failed installation left residue")
	}
}

func TestLedgerPublication(t *testing.T) {
	o, _ := trialFixture(t)
	path := filepath.Join(o.Root, volume)
	v, err := os.OpenRoot(path)
	must(t, err)
	defer v.Close()
	tree := volumeTree{v, o.Root}
	must(t, os.Mkdir(filepath.Join(o.Root, ledger), 0700))
	foreign := snapshot(t, o.Root)
	if publishLedger(tree, "device") == nil || snapshot(t, o.Root) != foreign {
		t.Fatal("existing ledger changed or temp leaked")
	}
	must(t, os.Remove(filepath.Join(o.Root, ledger)))
	must(t, publishLedger(tree, "device"))
	must(t, verifyEntry(tree, ledger+"/owner", dataEntry(manualMarker("device"), 0600)))
	before := snapshot(t, o.Root)
	if publishLedger(tree, "other") == nil || snapshot(t, o.Root) != before {
		t.Fatal("existing owner replaced")
	}
}

func TestBackupBeforePending(t *testing.T) {
	o, h := trialFixture(t)
	orig := snapshot(t, o.Root)
	trialDo(t, "install", trialPlan(t, "install", o, h), h)
	checkpoint(t, o.Root, newHistory)
	a := Options{Root: o.Root, ValidateConfig: o.ValidateConfig}
	first := trialPlan(t, "disable", a, h)
	fail := h
	interruption := errors.New("backup interruption")
	fail.afterBackup = func() error { return interruption }
	if _, err := trial("trial-disable", "", first, fail); !errors.Is(err, interruption) {
		t.Fatal(err)
	}
	trialDo(t, "verify", a, h)
	checkpoint(t, o.Root, "INSERT INTO traffic VALUES(42,2,1)")
	trialReject(t, "disable", first, h)
	trialDo(t, "disable", trialPlan(t, "disable", a, h), h)
	u := trialPlan(t, "uninstall", a, h)
	u.KeepData = true
	result := trialDo(t, "uninstall", u, h)
	clear := trialPlan(t, "purge", a, h)
	clear.ConfirmPurge = result.Revision
	trialDo(t, "purge", clear, h)
	if snapshot(t, o.Root) != orig {
		t.Fatal("unreferenced backup or other residue")
	}
}
