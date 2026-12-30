package lifecycle

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"homelab-agent/internal/auth"
)

func checkpoint(t *testing.T, root, statement string) {
	t.Helper()
	path := filepath.Join(root, history)
	db, err := sql.Open("sqlite", path)
	must(t, err)
	_, err = db.Exec(statement)
	must(t, err)
	must(t, db.Close())
	must(t, os.Chmod(path, 0600))
}

const newHistory = "CREATE TABLE IF NOT EXISTS settings(k INTEGER PRIMARY KEY, paused INTEGER NOT NULL);" +
	"INSERT INTO settings VALUES(1,0);" +
	"CREATE TABLE IF NOT EXISTS events(t INTEGER,id TEXT,kind TEXT,before TEXT,after TEXT);" +
	"CREATE TABLE IF NOT EXISTS traffic(t INTEGER PRIMARY KEY,u INTEGER,d INTEGER);"

func versionTwo(o Options) Options {
	o.Bundle, o.SHA256, o.Config = "two", sum([]byte("two")), ""
	return o
}

func TestManualUpgradeRollback(t *testing.T) {
	for _, timing := range []string{"existing-history", "new-history"} {
		t.Run(timing, func(t *testing.T) {
			o, h := trialFixture(t)
			first := trialDo(t, "install", trialPlan(t, "install", o, h), h)
			if timing == "existing-history" {
				checkpoint(t, o.Root, newHistory)
			}
			bare := Options{Root: o.Root, ValidateConfig: o.ValidateConfig}
			up := trialPlan(t, "upgrade", versionTwo(o), h)
			trialReject(t, "upgrade", versionTwo(o), h)
			trialReject(t, "plan", Options{Root: o.Root, ValidateConfig: o.ValidateConfig, PlanAction: "rollback"}, h)
			updated := trialDo(t, "upgrade", up, h)
			if updated.Release != up.SHA256 || updated.Phase != "installed" || updated.Revision == first.Revision {
				t.Fatal(updated)
			}
			if _, err := os.Stat(filepath.Join(o.Root, app+"/dist/assets/one.js")); !os.IsNotExist(err) {
				t.Fatal("stale release asset")
			}
			same := versionTwo(o)
			same.PlanAction = "upgrade"
			trialReject(t, "plan", same, h)
			back := trialPlan(t, "rollback", bare, h)
			if timing == "new-history" {
				checkpoint(t, o.Root, newHistory)
			}
			checkpoint(t, o.Root, "INSERT INTO traffic VALUES(50,100,200); UPDATE settings SET paused=1;")
			trialReject(t, "rollback", back, h)
			back = trialPlan(t, "rollback", bare, h)
			const path = app + "/auth.json"
			var login auth.Config
			must(t, json.Unmarshal(get(t, o.Root, path), &login))
			login.SessionVersion++
			b, err := json.Marshal(login)
			must(t, err)
			put(t, o.Root, path, b)
			trialReject(t, "rollback", back, h)
			db := sum(get(t, o.Root, history))
			back = trialPlan(t, "rollback", bare, h)
			reverted := trialDo(t, "rollback", back, h)
			if reverted.Release != first.Release || reverted.HistoryHash != db || sum(get(t, o.Root, history)) != db || sum(get(t, o.Root, path)) != sum(b) {
				t.Fatal("binary rollback lost history or invalidated logout")
			}
			if string(get(t, o.Root, binary)) != "releaseone" || string(get(t, o.Root, app+"/dist/assets/one.js")) != "jsone" {
				t.Fatal("program and static files did not roll back together")
			}
			for _, name := range append([]string{app + "/dist/assets/two.js"}, serviceFiles...) {
				if _, err := os.Lstat(filepath.Join(o.Root, name)); !os.IsNotExist(err) {
					t.Fatal("unexpected file", name)
				}
			}
			trialDo(t, "verify", bare, h)
			trialReject(t, "rollback", back, h)
		})
	}
}

func TestManualReleaseGuards(t *testing.T) {
	for _, failure := range []string{"drift", "schema", "version", "backup", "manifest", "occupied", "foreign", "wrong-parameter"} {
		t.Run(failure, func(t *testing.T) {
			o, h := trialFixture(t)
			installed := trialDo(t, "install", trialPlan(t, "install", o, h), h)
			checkpoint(t, o.Root, newHistory)
			bare := Options{Root: o.Root, ValidateConfig: o.ValidateConfig}
			up := trialPlan(t, "upgrade", versionTwo(o), h)
			if failure == "drift" {
				checkpoint(t, o.Root, "INSERT INTO traffic VALUES(1,2,3)")
				trialReject(t, "upgrade", up, h)
				return
			}
			trialDo(t, "upgrade", up, h)
			back := trialPlan(t, "rollback", bare, h)
			switch failure {
			case "schema":
				checkpoint(t, o.Root, "ALTER TABLE traffic ADD COLUMN extra INTEGER")
			case "version":
				checkpoint(t, o.Root, "PRAGMA user_version=2")
			case "backup":
				put(t, o.Root, objects+"/"+sum([]byte("releaseone")), []byte("other"))
			case "manifest":
				put(t, o.Root, ledger+"/"+installed.Revision+".json", []byte("{}"))
			case "occupied":
				put(t, o.Root, history+"-wal", []byte("active"))
			case "foreign":
				put(t, o.Root, app+"/unrelated", []byte("preserve"))
			case "wrong-parameter":
				back.Config = o.Config
			}
			trialReject(t, "rollback", back, h)
			back.PlanAction, back.ConfirmPlan = "rollback", ""
			trialReject(t, "plan", back, h)
		})
	}
}

func TestManualRetainedConfigure(t *testing.T) {
	o, h := trialFixture(t)
	trialDo(t, "install", trialPlan(t, "install", o, h), h)
	bare := Options{Root: o.Root, ValidateConfig: o.ValidateConfig}
	request := bare
	request.Config = o.Config
	request.PlanAction = "configure"
	trialReject(t, "plan", request, h)
	checkpoint(t, o.Root, newHistory)
	db := sum(get(t, o.Root, history))
	trialDo(t, "disable", trialPlan(t, "disable", bare, h), h)
	remove := trialPlan(t, "uninstall", bare, h)
	remove.KeepData = true
	retained := trialDo(t, "uninstall", remove, h)
	var login auth.Config
	must(t, json.Unmarshal(get(t, o.Config, "auth.json"), &login))
	login.ProxySecretHex = revision()
	changed, err := json.Marshal(login)
	must(t, err)
	put(t, o.Config, "auth.json", changed)
	trialReject(t, "plan", request, h)
	login.SessionSecretHex = revision()
	changed, err = json.Marshal(login)
	must(t, err)
	put(t, o.Config, "auth.json", changed)
	request.PlanAction = ""
	edit := trialPlan(t, "configure", request, h)
	trialReject(t, "configure", edit, h)
	edit.ConfirmRevision = revision()
	trialReject(t, "configure", edit, h)
	edit.ConfirmRevision = retained.Revision
	site := get(t, o.Config, "site.json")
	put(t, o.Config, "site.json", append(site, ' '))
	trialReject(t, "configure", edit, h)
	edit = trialPlan(t, "configure", request, h)
	edit.ConfirmRevision = retained.Revision
	updated := trialDo(t, "configure", edit, h)
	if updated.Phase != "retained" || updated.Revision == retained.Revision || sum(get(t, o.Root, history)) != db || sum(get(t, o.Root, app+"/auth.json")) != sum(changed) {
		t.Fatal("unexpected profile change")
	}
	trialReject(t, "configure", edit, h)
	next := versionTwo(o)
	trialDo(t, "install", trialPlan(t, "install", next, h), h)
	trialDo(t, "verify", bare, h)
	if sum(get(t, o.Root, history)) != db || string(get(t, o.Root, app+"/site.json")) != string(append(site, ' ')) {
		t.Fatal("reinstallation lost retained profile or history")
	}
}

func TestManualReleaseRecovery(t *testing.T) {
	for _, action := range []string{"upgrade", "rollback", "configure"} {
		t.Run(action, func(t *testing.T) {
			o, h := trialFixture(t)
			trialDo(t, "install", trialPlan(t, "install", o, h), h)
			bare := Options{Root: o.Root, ValidateConfig: o.ValidateConfig}
			options := versionTwo(o)
			switch action {
			case "rollback":
				trialDo(t, "upgrade", trialPlan(t, "upgrade", options, h), h)
				options = bare
			case "configure":
				trialDo(t, "disable", trialPlan(t, "disable", bare, h), h)
				remove := trialPlan(t, "uninstall", bare, h)
				remove.KeepData = true
				trialDo(t, "uninstall", remove, h)
				options = bare
				options.Config = o.Config
				put(t, o.Config, "site.json", append(get(t, o.Config, "site.json"), ' '))
			}
			before := trialDo(t, "verify", bare, h)
			plan := trialPlan(t, action, options, h)
			if action == "configure" {
				plan.ConfirmRevision = before.Revision
			}
			injected := h
			injected.afterFile = func(string) error { return errors.New("injected failure") }
			if _, err := trial("trial-"+action, "", plan, injected); err == nil {
				t.Fatal("failure ignored")
			}
			if trialDo(t, "verify", bare, h).Revision != before.Revision {
				t.Fatal("partial commit")
			}
			func() {
				defer func() {
					if recover() != "interrupted" {
						t.Fatal("interruption not reached")
					}
				}()
				injected.afterFile = func(string) error { panic("interrupted") }
				trial("trial-"+action, "", plan, injected)
			}()
			trialReject(t, "verify", bare, h)
			restored := trialDo(t, "recover", trialPlan(t, "recover", bare, h), h)
			if restored.Pending || restored.Revision != before.Revision || restored.Phase != before.Phase {
				t.Fatal("wrong restoration", restored)
			}
			trialDo(t, "verify", bare, h)
			trialDo(t, action, plan, h)
		})
	}
}
