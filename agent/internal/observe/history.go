package observe

import (
	"cmp"
	"database/sql"
	"errors"
	_ "modernc.org/sqlite"
	"os"
	"path/filepath"
	"slices"
	"time"
)

type history struct {
	db           *sql.DB
	ready        func() error
	paused       bool
	days         int
	lastFlush    int64
	events       []event
	hours        []window
	dirty        bool
	newEvents    int
	pendingHours int
}

func openHistory(dir string, days int, ready func() error, now time.Time) (*history, error) {
	if err := ready(); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "history.db")
	for _, ext := range []string{"", "-wal", "-shm", "-journal"} {
		st, err := os.Lstat(path + ext)
		if !os.IsNotExist(err) && (err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0) {
			return nil, errors.New("unsafe database file")
		}
	}
	f, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	if e = f.Close(); e != nil {
		return nil, e
	}
	db, e := sql.Open("sqlite", path)
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	h := &history{db: db, days: days, ready: ready, hours: []window{}, events: []event{}}
	if e = h.load(now.UnixMilli()); e != nil {
		db.Close()
		return nil, e
	}
	return h, nil
}

func (h *history) load(ms int64) error {
	_, e := h.db.Exec(`PRAGMA busy_timeout=1000; PRAGMA journal_mode=WAL;
 PRAGMA secure_delete=ON; PRAGMA journal_size_limit=1048576;
 CREATE TABLE IF NOT EXISTS settings(k INTEGER PRIMARY KEY, paused INTEGER NOT NULL);
 INSERT OR IGNORE INTO settings VALUES(1,0);
 CREATE TABLE IF NOT EXISTS events(t INTEGER,id TEXT,kind TEXT,before TEXT,after TEXT);
 CREATE TABLE IF NOT EXISTS traffic(t INTEGER PRIMARY KEY,u INTEGER,d INTEGER);`)
	if e != nil {
		return e
	}
	if e = h.db.QueryRow("SELECT paused FROM settings WHERE k=1").Scan(&h.paused); e != nil {
		return e
	}
	rows, e := h.db.Query("SELECT t,id,kind,before,after FROM events ORDER BY rowid DESC LIMIT 1000")
	if e != nil {
		return e
	}
	for rows.Next() {
		var v event
		if e = rows.Scan(&v.Time, &v.ID, &v.Kind, &v.Before, &v.After); e != nil {
			rows.Close()
			return e
		}
		h.events = append(h.events, v)
	}
	if e = rows.Close(); e != nil {
		return e
	}
	if e = rows.Err(); e != nil {
		return e
	}
	rows, e = h.db.Query("SELECT t,u,d FROM traffic ORDER BY t")
	if e != nil {
		return e
	}
	for rows.Next() {
		var w window
		if e = rows.Scan(&w.Time, &w.Upload, &w.Download); e != nil {
			rows.Close()
			return e
		}
		h.hours = append(h.hours, w)
	}
	if e = rows.Close(); e != nil {
		return e
	}
	if e = rows.Err(); e != nil {
		return e
	}
	return h.append(ms, nil, nil)
}
func (h *history) append(ms int64, events []event, hours []window) error {
	h.newEvents += len(events)
	for _, x := range hours {
		// A wall-clock correction may put the next valid interval before
		// the last stored bucket. Preserve both and flush from this position.
		idx, found := slices.BinarySearchFunc(h.hours, x.Time, func(w window, t int64) int { return cmp.Compare(w.Time, t) })
		if found {
			h.hours[idx].Upload += x.Upload
			h.hours[idx].Download += x.Download
		} else {
			h.hours = slices.Insert(h.hours, idx, x)
			h.pendingHours++
		}
		h.pendingHours = max(h.pendingHours, len(h.hours)-idx)
	}
	if len(events) > 0 {
		newList := make([]event, 0, len(events)+len(h.events))
		for i := len(events) - 1; i >= 0; i-- {
			newList = append(newList, events[i])
		}
		h.events = append(newList, h.events...)
	}
	cutoff := ms - int64(h.days)*86400000
	if len(h.events) > 1000 {
		h.events = h.events[:1000]
		h.dirty = true
	}
	// Insertion order survives clock corrections. Expired rows may be in
	// the middle of the list after the clock has been set back.
	count := len(h.events)
	h.events = slices.DeleteFunc(h.events, func(v event) bool { return v.Time < cutoff })
	if len(h.events) < count {
		h.dirty = true
	}
	for len(h.hours) > 0 && h.hours[0].Time < cutoff {
		h.hours = h.hours[1:]
		h.dirty = true
	}
	if len(hours)+len(events) > 0 {
		h.dirty = true
	}
	if h.dirty && (ms < h.lastFlush || ms-h.lastFlush >= 60000 || len(events) > 0) {
		return h.flush(ms)
	}
	return nil
}
func (h *history) flush(ms int64) error {
	if e := h.ready(); e != nil {
		return e
	}
	tx, e := h.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if _, e = tx.Exec("UPDATE settings SET paused=? WHERE k=1", h.paused); e != nil {
		return e
	}
	// Only write newly observed transitions and affected hour buckets.
	if len(h.events) == 0 {
		if _, e = tx.Exec("DELETE FROM events"); e != nil {
			return e
		}
	}
	for i := min(h.newEvents, len(h.events)) - 1; i >= 0; i-- {
		v := h.events[i]
		if _, e = tx.Exec("INSERT INTO events VALUES(?,?,?,?,?)", v.Time, v.ID, v.Kind, v.Before, v.After); e != nil {
			return e
		}
	}
	if _, e = tx.Exec("DELETE FROM events WHERE t < ?", ms-int64(h.days)*86400000); e != nil {
		return e
	}
	if _, e = tx.Exec("DELETE FROM events WHERE rowid IN (SELECT rowid FROM events ORDER BY rowid DESC LIMIT -1 OFFSET ?)", len(h.events)); e != nil {
		return e
	}
	if len(h.hours) == 0 {
		if _, e = tx.Exec("DELETE FROM traffic"); e != nil {
			return e
		}
	} else if _, e = tx.Exec("DELETE FROM traffic WHERE t < ?", h.hours[0].Time); e != nil {
		return e
	}
	for _, w := range h.hours[max(0, len(h.hours)-h.pendingHours):] {
		if _, e = tx.Exec("INSERT INTO traffic VALUES(?,?,?) ON CONFLICT(t) DO UPDATE SET u=excluded.u,d=excluded.d WHERE u!=excluded.u OR d!=excluded.d", w.Time, w.Upload, w.Download); e != nil {
			return e
		}
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	h.dirty = false
	h.pendingHours = 0
	h.newEvents = 0
	h.lastFlush = ms
	return nil
}
