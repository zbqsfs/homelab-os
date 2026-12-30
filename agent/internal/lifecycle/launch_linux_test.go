package lifecycle

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLaunchModeBinding(t *testing.T) {
	installed, separate := "/"+app, "/"+app+"-probe"
	if !validLaunchDir(installed, "observe") || !validLaunchDir(separate, "probe") ||
		validLaunchDir(separate, "observe") || validLaunchDir(installed, "probe") ||
		validLaunchDir(separate, "other") || validLaunchDir(installed, "") {
		t.Fatal("launch mode and installation directory must match")
	}
}

func TestLaunchAfterTransaction(t *testing.T) {
	o, h := trialFixture(t)
	installed := trialDo(t, "install", trialPlan(t, "install", o, h), h)
	root, err := os.OpenRoot(filepath.Join(o.Root, volume))
	must(t, err)
	defer root.Close()
	tree := volumeTree{root, o.Root}
	path := filepath.Join(o.Root, binary)
	exe, err := os.Open(path)
	must(t, err)
	defer exe.Close()
	mapped, err := exe.Stat()
	must(t, err)
	check := func() error { return checkInstalled(tree, installed.Device, mapped) }
	must(t, check())
	another, err := os.Stat(filepath.Join(o.Root, app, "auth.json"))
	must(t, err)
	if checkInstalled(tree, installed.Device, another) == nil {
		t.Fatal("stale process")
	}
	if checkInstalled(tree, "different-device", mapped) == nil {
		t.Fatal("owner marker ignored")
	}
	target := app + "/dist/index.html"
	original := get(t, o.Root, target)
	put(t, o.Root, target, []byte("changed"))
	if check() == nil {
		t.Fatal("unexpected assets")
	}
	put(t, o.Root, target, original)
	must(t, check())
	o = Options{Root: o.Root, ValidateConfig: o.ValidateConfig}
	trialDo(t, "disable", trialPlan(t, "disable", o, h), h)
	if check() == nil {
		t.Fatal("mapped process resumed after disable")
	}
	must(t, os.Chmod(path, 0700))
	current, err := os.Stat(path)
	must(t, err)
	if checkInstalled(tree, installed.Device, current) == nil {
		t.Fatal("chmod bypassed disabled ledger")
	}
}

func TestGroupOwnership(t *testing.T) {
	for _, kind := range []string{"idle", "child", "populated", "process", "invalid", "missing", "frozen", "freeze-pending", "freeze-missing", "state-missing", "conflict"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			put(t, dir, "cgroup.procs", nil)
			put(t, dir, "cgroup.events", []byte("populated 0\nfrozen 0\n"))
			put(t, dir, "cgroup.freeze", []byte("0\n"))
			switch kind {
			case "child":
				must(t, os.Mkdir(filepath.Join(dir, "nested"), 0700))
			case "populated":
				put(t, dir, "cgroup.events", []byte("populated 1\nfrozen 0\n"))
			case "frozen":
				put(t, dir, "cgroup.events", []byte("populated 0\nfrozen 1\n"))
			case "freeze-pending":
				put(t, dir, "cgroup.freeze", []byte("1\n"))
			case "freeze-missing":
				must(t, os.Remove(filepath.Join(dir, "cgroup.freeze")))
			case "state-missing":
				put(t, dir, "cgroup.events", []byte("populated 0\n"))
			case "conflict":
				put(t, dir, "cgroup.events", []byte("populated 0\nfrozen 0\npopulated 1\n"))
			case "invalid":
				put(t, dir, "cgroup.events", []byte("frozen 0\n"))
			case "missing":
				dir = filepath.Join(dir, "missing")
			case "process":
				put(t, dir, "cgroup.procs", []byte("2\n"))
			}
			if (CheckIdleGroup(dir) == nil) != (kind == "idle") {
				t.Fatal(kind)
			}
			withdrawable := kind == "idle" || kind == "frozen" || kind == "freeze-pending" || kind == "freeze-missing" || kind == "state-missing"
			if (checkIdleGroup(dir, false) == nil) != withdrawable {
				t.Fatal("incorrect withdrawal decision", kind)
			}
		})
	}
}
