package lifecycle

import (
	"database/sql"
	"encoding/json"
	"errors"
	"homelab-agent/internal/auth"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func put(t *testing.T, root, p string, data []byte) {
	t.Helper()
	file := filepath.Join(root, p)
	must(t, os.MkdirAll(filepath.Dir(file), 0700))
	must(t, os.WriteFile(file, data, 0600))
}
func get(t *testing.T, root, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, p))
	must(t, err)
	return b
}
func fixture(t *testing.T) (Options, hooks) {
	root := t.TempDir()
	must(t, os.Chmod(root, 0700))
	cfg := t.TempDir()
	for _, d := range []string{volume + "/apps", "etc/init.d", "etc/rc.d", "lib/upgrade/keep.d"} {
		must(t, os.MkdirAll(filepath.Join(root, d), 0700))
	}
	inv, err := os.ReadFile("../../../deploy/observe/offline.example.json")
	must(t, err)
	put(t, root, marker, inv)
	put(t, root, "etc/sysupgrade.conf", []byte("another component\n"))
	put(t, cfg, "site.json", []byte(`{"storageMounts":{"primaryMount":"/mnt/hl-data","primaryBlockDev":"/dev/disk/by-uuid/REPLACE-WITH-VERIFIED-ID","routerDataDir":"/mnt/hl-data/apps/hl-home"}}`))
	put(t, cfg, "observe.json", []byte(`{"version":1,"mode":"observe","clients":["192.0.2.101"],"retentionDays":7}`))
	b, err := json.Marshal(map[string]any{"enabled": true, "saltHex": revision(), "hashHex": sum([]byte(revision())), "sessionSecretHex": revision(), "proxySecretHex": revision()})
	must(t, err)
	put(t, cfg, "auth.json", b)
	o := Options{Root: root, Config: cfg, Bundle: "one", SHA256: sum([]byte("one")), ValidateConfig: func(string) error { return nil }}
	h := hooks{bundle: func(v string) (string, map[string][]byte, error) {
		return sum([]byte(v)), map[string][]byte{binary: []byte("release" + v), app + "/dist/index.html": []byte(v), app + "/dist/assets/" + v + ".js": []byte("js" + v)}, nil
	}}
	return o, h
}
func snapshot(t *testing.T, root string) string {
	t.Helper()
	tree := map[string]string{}
	must(t, filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		tree[p] = info.Mode().String()
		if !d.IsDir() {
			if info.Mode()&fs.ModeSymlink != 0 {
				link, err := os.Readlink(p)
				if err != nil {
					return err
				}
				tree[p] += link
			} else {
				tree[p] += sum(get(t, p, ""))
			}
		}
		return nil
	}))
	return digestOf(tree)
}
func apply(t *testing.T, op string, o Options, h hooks) Report {
	t.Helper()
	report, err := run(op, o, h)
	if err != nil {
		t.Fatalf("%s failed %v %#v", op, err, report)
	}
	return report
}
func blocked(t *testing.T, op string, o Options, h hooks) {
	t.Helper()
	raw := snapshot(t, o.Root)
	if _, err := run(op, o, h); err == nil {
		t.Fatalf("expected %s blocked", op)
	}
	if raw != snapshot(t, o.Root) {
		t.Fatalf("%s changed image before passing checks", op)
	}
}

func TestLifecycleT11(t *testing.T) {
	o, h := fixture(t)
	before := snapshot(t, o.Root)
	for _, op := range []string{"plan", "preflight"} {
		report := apply(t, op, o, h)
		if len(report.Changes) < 9 || snapshot(t, o.Root) != before {
			t.Fatal("incomplete or mutating plan")
		}
	}
	first := apply(t, "install", o, h)
	if first.Phase != "installed" || first.Release != o.SHA256 {
		t.Fatal(first)
	}
	apply(t, "verify", o, h)
	// A checkpointed, stopped SQLite history is eligible only after audit.
	dbPath := filepath.Join(o.Root, history)
	db, err := sql.Open("sqlite", dbPath)
	must(t, err)
	_, err = db.Exec("CREATE TABLE events(t INTEGER,id TEXT,kind TEXT,before TEXT,after TEXT); CREATE TABLE settings(k INTEGER PRIMARY KEY, paused INTEGER NOT NULL); CREATE TABLE traffic(t INTEGER PRIMARY KEY,u INTEGER,d INTEGER); INSERT INTO settings VALUES(1,0)")
	must(t, err)
	must(t, db.Close())
	must(t, os.Chmod(dbPath, 0600))
	o.Config = ""
	o.Bundle = "two"
	o.SHA256 = sum([]byte(o.Bundle))
	blocked(t, "upgrade", o, h)
	o.HistorySHA256 = apply(t, "audit", o, h).HistoryHash
	if o.HistorySHA256 == "" {
		t.Fatal("missing history acknowledgement")
	}
	upgrade := apply(t, "upgrade", o, h)
	if string(get(t, o.Root, app+"/dist/index.html")) != "two" || upgrade.Release != o.SHA256 {
		t.Fatal(upgrade)
	}
	apply(t, "verify", o, h)
	rollback := apply(t, "rollback", o, h)
	if string(get(t, o.Root, binary)) != "releaseone" || rollback.Release != first.Release {
		t.Fatal(rollback)
	}
	failed := h
	failed.beforeVerify = func() error { return errors.New("simulated verification failure") }
	if _, err := run("upgrade", o, failed); err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("unexpected verification outcome %v", err)
	}
	if apply(t, "verify", o, h).Revision != rollback.Revision {
		t.Fatal("failed release became current")
	}
	apply(t, "disable", o, h)
	if _, err := os.Lstat(filepath.Join(o.Root, startLink)); !os.IsNotExist(err) {
		t.Fatal("still enabled")
	}
	blocked(t, "uninstall", o, h)
	o.KeepData = true
	apply(t, "uninstall", o, h)
	apply(t, "uninstall", o, h)
	if sum(get(t, o.Root, history)) != o.HistorySHA256 {
		t.Fatal("history changed")
	}
	apply(t, "install", o, h)
	retained := apply(t, "uninstall", o, h)
	blocked(t, "purge", o, h)
	o.ConfirmPurge = retained.Revision
	apply(t, "purge", o, h)
	after := snapshot(t, o.Root)
	apply(t, "purge", o, h)
	if report := apply(t, "audit", o, h); report.Phase != "clean" || len(report.Retained) != 1 || snapshot(t, o.Root) != after {
		t.Fatal(report)
	}
	if _, err := os.Lstat(filepath.Join(o.Root, app)); !os.IsNotExist(err) {
		t.Fatal("residual app")
	}
	if string(get(t, o.Root, "etc/sysupgrade.conf")) != "another component\n" {
		t.Fatal("unrelated state changed")
	}
}

func TestLifecycleRecovery(t *testing.T) {
	t.Run("initial failure", func(t *testing.T) {
		o, h := fixture(t)
		h.afterFile = func(string) error { return errors.New("injected install failure") }
		if _, err := run("install", o, h); err == nil || !strings.Contains(err.Error(), "rolled back") {
			t.Fatal(err)
		}
		if apply(t, "audit", o, h).Phase != "clean" {
			t.Fatal("not clean after rollback")
		}
	})
	t.Run("interrupted upgrade", func(t *testing.T) {
		o, h := fixture(t)
		baseline := apply(t, "install", o, h)
		o.Config = ""
		o.Bundle = "two"
		o.SHA256 = sum([]byte(o.Bundle))
		// Mimic process exit after publishing one file, before state commit.
		func() {
			defer func() {
				if recover() != "abort" {
					t.Fatal("expected injected interruption")
				}
			}()
			crash := h
			crash.afterFile = func(string) error { panic("abort") }
			run("upgrade", o, crash)
		}()
		blocked(t, "upgrade", o, h)
		apply(t, "recover", o, h)
		if apply(t, "verify", o, h).Revision != baseline.Revision {
			t.Fatal("interrupted release not restored")
		}
	})
	t.Run("concurrent change", func(t *testing.T) {
		o, h := fixture(t)
		apply(t, "install", o, h)
		old := get(t, o.Root, initFile)
		injected := h
		injected.afterFile = func(string) error { put(t, o.Root, initFile, []byte("external")); return errors.New("stop") }
		o.KeepData = true
		if _, err := run("uninstall", o, injected); err == nil {
			t.Fatal("ignored conflict")
		}
		blocked(t, "recover", o, h)
		if string(get(t, o.Root, initFile)) != "external" {
			t.Fatal("overwrote unrelated edit")
		}
		put(t, o.Root, initFile, old)
		must(t, os.Chmod(filepath.Join(o.Root, initFile), 0700))
		apply(t, "recover", o, h)
		apply(t, "verify", o, h)
	})
}

func TestLifecycleT09(t *testing.T) {
	for _, what := range []string{"missing", "busy", "read-only", "full", "inodes", "pending", "pending-nikki", "wrong-device", "wrong-digest", "controllers", "ports", "unknown", "symlink", "lock", "no-auth", "delegation"} {
		t.Run(what, func(t *testing.T) {
			o, h := fixture(t)
			var i inventory
			must(t, json.Unmarshal(get(t, o.Root, marker), &i))
			switch what {
			case "missing":
				i.Mounted = false
			case "busy":
				i.Idle = false
			case "read-only":
				i.Writable = false
			case "full":
				i.FreeBytes = 1024
			case "inodes":
				i.FreeInodes = 4
			case "pending":
				put(t, o.Root, "etc/homelab-safeops/pending.json", []byte("{}"))
			case "pending-nikki":
				put(t, o.Root, app+"/nikki-mixin.pending-rollback.yaml", []byte("{}"))
			case "wrong-device":
				i.Device = "/dev/other"
			case "wrong-digest":
				o.SHA256 = "other"
			case "controllers":
				i.Controllers = []string{"cpu", "pids"}
			case "delegation":
				i.Delegated = nil
			case "ports":
				i.Listeners = []int{4180}
			case "unknown":
				put(t, o.Root, initFile, []byte("other"))
			case "symlink":
				must(t, os.Symlink(t.TempDir(), filepath.Join(o.Root, app)))
			case "lock":
				r, f, err := openImage(o.Root)
				must(t, err)
				defer r.Close()
				defer f.Close()
			case "no-auth":
				put(t, o.Config, "auth.json", []byte(`{"enabled":false}`))
			}
			b, err := json.Marshal(i)
			must(t, err)
			put(t, o.Root, marker, b)
			blocked(t, "preflight", o, h)
			blocked(t, "install", o, h)
		})
	}
}

func TestHouseholdLayout(t *testing.T) {
	const device = "/dev/disk/by-uuid/12345678-1234-abcd-ABCD-123456789012"
	mount := t.TempDir()
	apps := filepath.Join(mount, "apps")
	check := func() error { return checkHouseholdLayout(mount, device) }
	if check() == nil {
		t.Fatal("accepted missing apps directory")
	}
	must(t, os.Mkdir(apps, 0700))
	must(t, check())
	for _, invalid := range []string{"", "/dev/vdb", "/dev/disk/by-uuid/REPLACE-WITH-VERIFIED-ID", device + "/..", device[:len(device)-1]} {
		if checkHouseholdLayout(mount, invalid) == nil {
			t.Fatal("accepted unreviewed device path")
		}
	}
	must(t, os.Chmod(mount, 0720))
	if check() == nil {
		t.Fatal("accepted group-writable mount")
	}
	must(t, os.Chmod(mount, 0700))
	must(t, os.Chmod(apps, 0750))
	if check() == nil {
		t.Fatal("accepted non-private apps")
	}
	must(t, os.Remove(apps))
	must(t, os.Symlink(t.TempDir(), apps))
	if check() == nil {
		t.Fatal("accepted symlinked apps")
	}
}

func TestTrialReserve(t *testing.T) {
	must(t, checkTrialReserve(20, 100))
	must(t, checkTrialReserve(21, 101))
	if checkTrialReserve(0, 0) == nil || checkTrialReserve(101, 100) == nil ||
		checkTrialReserve(20, 101) == nil || checkTrialReserve(19, 100) == nil {
		t.Fatal("accepted invalid or insufficient free space")
	}
}

func TestMountIdentityAndPermissions(t *testing.T) {
	valid := "8 6 254:5 / /mnt/hl-data rw,relatime - ext4 /dev/disk rw"
	check := func(lines string) error { return checkMount(lines, "/"+volume, "/"+app, "254:5") }
	must(t, check(valid))
	for _, fsType := range []string{"xfs", "btrfs"} {
		if check(strings.Replace(valid, "ext4", fsType, 1)) == nil {
			t.Fatal("accepted non-ext4 household volume")
		}
	}
	for _, s := range []string{"", valid + "\n" + valid, valid + "\n9 8 0:23 / /mnt/hl-data/apps rw - tmpfs none rw", valid + "\n9 8 0:23 / /mnt/hl-data/apps/hl-home/dist rw - tmpfs none rw", strings.ReplaceAll(valid, "254:5", "254:4"), strings.ReplaceAll(valid, "rw", "ro"), strings.ReplaceAll(valid, "relatime", "noexec")} {
		if check(s) == nil {
			t.Fatal("accepted unsuitable mount", s)
		}
	}
	if !slices.Equal(tcpPorts("0: 0100007F:1054 00000000:0000 0A\n1: 0100007F:115B 00000000:0000 01"), []int{4180}) {
		t.Fatal("incorrect port inventory")
	}
	if _, err := Run("install", Options{Root: "/"}); err == nil {
		t.Fatal("must reject live host")
	}
}

func TestLogoutPersistsAcrossRollback(t *testing.T) {
	o, h := fixture(t)
	cfg := o.Config
	apply(t, "install", o, h)
	o.Config = ""
	o.Bundle = "two"
	o.SHA256 = sum([]byte(o.Bundle))
	apply(t, "upgrade", o, h)
	var a auth.Config
	must(t, json.Unmarshal(get(t, o.Root, app+"/auth.json"), &a))
	a.SessionVersion++
	b, err := json.Marshal(a)
	must(t, err)
	put(t, o.Root, app+"/auth.json", b)
	apply(t, "rollback", o, h)
	if sum(get(t, o.Root, app+"/auth.json")) != sum(b) {
		t.Fatal("session revocation reverted")
	}
	a.SessionVersion++
	a.ProxySecretHex = revision()
	bad, err := json.Marshal(a)
	must(t, err)
	put(t, o.Root, app+"/auth.json", bad)
	blocked(t, "disable", o, h)
	put(t, o.Root, app+"/auth.json", b)
	o.KeepData = true
	o.Config = cfg
	revision := apply(t, "uninstall", o, h).Revision
	put(t, cfg, "auth.json", bad)
	blocked(t, "configure", o, h)
	o.ConfirmRevision = revision
	apply(t, "configure", o, h)
	apply(t, "audit", o, h)
	if sum(get(t, o.Root, app+"/auth.json")) != sum(bad) {
		t.Fatal("credential rotation failed")
	}
}
