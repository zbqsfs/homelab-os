package lifecycle

import (
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"strings"

	"homelab-agent/internal/auth"
)

// The observer has no downgrade migration. A readable subset of columns is
// insufficient: a previous release can also insert complete rows by position.
// Reject new schemas rather than replacing the active database with a backup.
func checkReleaseSchema(db *sql.DB) error {
	unsupported := errors.New("release change requires the unmodified observer v1 history schema")
	var version int
	if db.QueryRow("PRAGMA user_version").Scan(&version) != nil || version != 0 {
		return unsupported
	}
	want := map[string]string{
		"events":   "createtableevents(tinteger,idtext,kindtext,beforetext,aftertext)",
		"settings": "createtablesettings(kintegerprimarykey,pausedintegernotnull)",
		"traffic":  "createtabletraffic(tintegerprimarykey,uinteger,dinteger)",
	}
	rows, err := db.Query("SELECT name, sql FROM sqlite_schema")
	if err != nil {
		return unsupported
	}
	defer rows.Close()
	for rows.Next() {
		var name, stmt string
		if rows.Scan(&name, &stmt) != nil || want[name] == "" ||
			strings.Join(strings.Fields(strings.ToLower(stmt)), "") != want[name] {
			return unsupported
		}
		delete(want, name)
	}
	if rows.Err() != nil || len(want) != 0 {
		return unsupported
	}
	return nil
}

func checkAuthRotation(r tree, before, next state, b []byte) error {
	const path = app + "/auth.json"
	current, raw, err := inspect(r, path, maxMetadata)
	var old, updated auth.Config
	if err != nil || current != before.Files[path] || json.Unmarshal(raw, &old) != nil || json.Unmarshal(b, &updated) != nil {
		return errors.New("cannot verify retained authentication")
	}
	// A password or proxy change alone does not invalidate signed cookies.
	// A freshly initialized signing key may have a new epoch starting at one.
	if strings.EqualFold(strings.TrimSpace(old.SessionSecretHex), strings.TrimSpace(updated.SessionSecretHex)) && next.SessionVersion <= before.SessionVersion {
		return errors.New("rotate the session key or advance the session version when changing authentication")
	}
	return nil
}

func releasePath(path string) bool {
	return path == binary || strings.HasPrefix(path, app+"/dist/")
}

// A later view of an installed revision can include a newer SQLite checkpoint
// and logout counter. No other drift is legitimate between transactions.
func sameInstalledRevision(old, now state) bool {
	if !old.Manual || old.Phase != "installed" || now.SessionVersion < old.SessionVersion ||
		(now.SessionVersion == old.SessionVersion && old.Files[app+"/auth.json"] != now.Files[app+"/auth.json"]) {
		return false
	}
	old.Files = maps.Clone(old.Files)
	old.Files[app+"/auth.json"] = now.Files[app+"/auth.json"]
	old.SessionVersion = now.SessionVersion
	if e, ok := now.Files[history]; ok {
		old.Files[history] = e
	}
	return digestOf(old) == digestOf(now)
}

func checkTrialRollback(r tree, tx transaction, current state) error {
	mismatch := errors.New("no verified manual upgrade to roll back")
	if tx.Operation != "trial-upgrade" || !validID(tx.Before.Revision) ||
		current.Revision != current.Rollback || !sameInstalledRevision(tx.After, current) ||
		tx.Before.AuthBase != tx.After.AuthBase || tx.Before.SessionVersion != tx.After.SessionVersion {
		return mismatch
	}
	// The rollback target must agree with the earlier committed record, not
	// just with the Before field of today's upgrade record.
	previous, err := readTx(r, ledger+"/"+tx.Before.Revision+".json")
	if err != nil || !sameInstalledRevision(previous.After, tx.Before) {
		return mismatch
	}
	for _, name := range []string{app + "/auth.json", app + "/observe.json", app + "/site.json", history} {
		if tx.Before.Files[name] != tx.After.Files[name] {
			return mismatch
		}
	}
	return nil
}
