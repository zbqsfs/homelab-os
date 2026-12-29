// Package actions runs explicit, expiring, single-target operations outside
// the web process. A committed intent precedes every possible remote write.
package actions

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"homelab-agent/internal/managed"
	"homelab-agent/internal/sysx"
)

var (
	ErrLocked  = errors.New("operator directory busy")
	ErrUnsafe  = errors.New("invalid or unapproved management policy")
	ErrStale   = errors.New("plan missing, expired, changed or not confirmed")
	ErrPending = errors.New("unresolved write: inspect original management console before acknowledging")
	ErrState   = errors.New("operator journal unavailable or damaged")
	validAlias = regexp.MustCompile("^[a-z][a-z0-9_-]{0,47}$")
)

type Policy struct {
	Version   int                       `json:"version"`
	Enabled   bool                      `json:"enabled"`
	Expires   time.Time                 `json:"expiresAt"`
	Protected map[string][]string       `json:"protected"`
	Targets   map[string]managed.Target `json:"targets"`
}
type Request struct {
	Dir, Op, Target, Value, Confirm string
}
type Plan struct {
	Token      string    `json:"token"`
	Parent     string    `json:"parent,omitempty"`
	Operation  string    `json:"operation"`
	Target     string    `json:"target"`
	Kind       string    `json:"kind"`
	Before     string    `json:"before"`
	After      string    `json:"after"`
	PolicyHash string    `json:"policyHash"`
	Created    time.Time `json:"created"`
	Expires    time.Time `json:"expires"`
}
type Event struct {
	Plan
	At     time.Time `json:"at"`
	Result string    `json:"result"`
}
type Journal struct {
	Version int     `json:"version"`
	Plan    *Plan   `json:"plan,omitempty"`
	Pending *Plan   `json:"pending,omitempty"`
	History []Event `json:"history"`
}
type driver interface {
	State(context.Context) (string, error)
	Change(context.Context, string, string) error
	Allows(string) bool
}
type runner struct {
	now     func() time.Time
	adapter func(managed.Target) driver
}

func checkOwner(fi os.FileInfo, mode os.FileMode) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid() && fi.Mode().Perm() == mode && (fi.IsDir() || fi.Mode().IsRegular() && st.Nlink == 1)
}
func read(dir, name string, v any) (string, error) {
	path := filepath.Join(dir, name)
	st, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !checkOwner(st, 0600) || st.IsDir() || st.Size() > 256<<10 {
		return "", ErrUnsafe
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil || dec.Decode(new(any)) != io.EOF {
		return "", ErrUnsafe
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw)), nil
}
func (p *Policy) valid(now time.Time) bool {
	if !p.Enabled || p.Version != 1 || !now.Before(p.Expires) || p.Expires.Sub(now) > 24*time.Hour || len(p.Targets) == 0 || len(p.Targets) > 32 {
		return false
	}
	for name, t := range p.Targets {
		if !validAlias.MatchString(name) || t.Validate() != nil || slices.Contains(p.Protected[t.Kind], t.ID) {
			return false
		}
		if (t.Kind == "pve" || t.Kind == "ha") && len(p.Protected[t.Kind]) == 0 {
			return false
		}
	}
	return true
}
func (j *Journal) save(dir string) error {
	raw, err := json.Marshal(j)
	if err != nil || len(raw) > 256<<10 || sysx.Replace(filepath.Join(dir, "operations-state.json"), raw, 0600, true) != nil {
		return ErrState
	}
	return nil
}
func (j *Journal) done(plan *Plan, result string, now time.Time) {
	j.History = append(j.History, Event{*plan, now, result})
	if len(j.History) > 100 {
		j.History = j.History[len(j.History)-100:]
	}
	j.Pending = nil
	j.Plan = nil
}
func Run(ctx context.Context, q Request) (any, error) {
	return (runner{func() time.Time { return time.Now().UTC() }, func(t managed.Target) driver { return t }}).run(ctx, q)
}
func (r runner) run(ctx context.Context, q Request) (any, error) {
	if resolved, err := filepath.EvalSymlinks(q.Dir); err != nil || !filepath.IsAbs(q.Dir) || resolved != q.Dir || q.Dir == "/" {
		return nil, ErrUnsafe
	}
	dir, err := os.Open(q.Dir)
	if err != nil {
		return nil, ErrUnsafe
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil || !info.IsDir() || !checkOwner(info, 0700) {
		return nil, ErrUnsafe
	}
	if unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		return nil, ErrLocked
	}
	// Pin all file operations to the directory we actually locked.
	d := fmt.Sprintf("/proc/self/fd/%d", dir.Fd())
	return r.locked(ctx, q, d)
}
func (r runner) locked(ctx context.Context, q Request, d string) (any, error) {
	j := Journal{Version: 1}
	if _, err := read(d, "operations-state.json", &j); (err != nil && !os.IsNotExist(err)) || j.Version != 1 || len(j.History) > 100 {
		return nil, ErrState
	}
	if q.Op == "audit" {
		return j, nil
	}
	if q.Op == "check" {
		var p Policy
		_, err := read(d, "operations.json", &p)
		if err != nil || !p.valid(r.now()) {
			return nil, ErrUnsafe
		}
		return map[string]any{"targets": len(p.Targets), "expiresAt": p.Expires, "pending": j.Pending != nil}, nil
	}
	now := r.now()
	if j.Pending != nil {
		// An operator may record independent inspection even after permission
		// expires. This never contacts the remote or claims a successful write.
		if q.Op != "acknowledge" || q.Confirm == "" || j.Pending.Token != q.Confirm || q.Target != j.Pending.Target || q.Value != "reviewed-in-native-console" {
			return nil, ErrPending
		}
		j.done(j.Pending, "manual-review", now)
		return j.History[len(j.History)-1], j.save(d)
	}
	var p Policy
	hash, err := read(d, "operations.json", &p)
	if err != nil || !p.valid(now) {
		return nil, ErrUnsafe
	}
	t, ok := p.Targets[q.Target]
	if !ok {
		return nil, ErrUnsafe
	}
	a := r.adapter(t)
	ctx, cancel := context.WithTimeout(ctx, 70*time.Second)
	defer cancel()
	switch q.Op {
	case "read":
		return a.State(ctx)
	case "plan", "undo-plan":
		plan := Plan{Operation: q.Op, Target: q.Target, Kind: t.Kind, After: q.Value, PolicyHash: hash}
		if q.Op == "undo-plan" {
			if q.Value != "" || q.Confirm == "" {
				return nil, ErrStale
			}
			for i := len(j.History) - 1; i >= 0; i-- {
				v := j.History[i]
				if v.Target != q.Target {
					continue
				}
				if v.Token != q.Confirm || v.PolicyHash != hash || v.Result != "verified" || v.Operation != "plan" {
					return nil, ErrStale
				}
				plan.Before = v.After
				plan.After = v.Before
				plan.Parent = v.Token
				break
			}
			if plan.Parent == "" {
				return nil, ErrStale
			}
		} else if q.Confirm != "" {
			return nil, ErrStale
		}
		if !a.Allows(plan.After) {
			return nil, ErrUnsafe
		}
		current, err := a.State(ctx)
		if err != nil {
			return nil, err
		}
		if !a.Allows(current) || current == plan.After || plan.Before != "" && current != plan.Before {
			return nil, managed.ErrConflict
		}
		plan.Before = current
		key := make([]byte, 16)
		if _, err = rand.Read(key); err != nil {
			return nil, err
		}
		plan.Token = hex.EncodeToString(key)
		plan.Created = r.now()
		plan.Expires = plan.Created.Add(2 * time.Minute)
		if p.Expires.Before(plan.Expires) {
			plan.Expires = p.Expires
		}
		if !plan.Expires.After(plan.Created) {
			return nil, ErrStale
		}
		j.Plan = &plan
		return plan, j.save(d)
	case "apply":
		return r.apply(ctx, q, d, t, a, &j, hash)
	}
	return nil, ErrUnsafe
}
func (r runner) apply(ctx context.Context, q Request, d string, t managed.Target, a driver, j *Journal, hash string) (any, error) {
	now := r.now()

	plan := j.Plan
	if plan == nil || q.Confirm == "" || plan.Token != q.Confirm || q.Target != plan.Target || plan.Kind != t.Kind || q.Value != plan.After || plan.PolicyHash != hash || now.Before(plan.Created) || !now.Before(plan.Expires) || !a.Allows(plan.Before) || !a.Allows(plan.After) || plan.After == plan.Before {
		return nil, ErrStale
	}
	current, err := a.State(ctx)
	if err != nil {
		return nil, err
	}
	if current != plan.Before {
		return nil, managed.ErrConflict
	}
	// Recheck the grant after a possibly slow read.
	now = r.now()
	verify, err := read(d, "operations.json", &Policy{})
	if err != nil || verify != hash || now.Before(plan.Created) || !now.Before(plan.Expires) {
		return nil, ErrStale
	}
	j.Plan = nil
	j.Pending = plan
	if err = j.save(d); err != nil {
		return nil, err
	}
	remaining := plan.Expires.Sub(r.now())
	if remaining <= 0 {
		j.done(plan, "expired", r.now())
		if j.save(d) != nil {
			return nil, ErrPending
		}
		return nil, ErrStale
	}
	attempt, stop := context.WithTimeout(ctx, remaining)
	defer stop()
	err = a.Change(attempt, plan.Before, plan.After)
	result := "verified"
	if err != nil {
		if !errors.Is(err, managed.ErrConflict) {
			return nil, ErrPending
		}
		result = "conflict"
	}
	j.done(plan, result, r.now())
	if e := j.save(d); e != nil {
		return nil, ErrPending
	}
	if err != nil {
		return nil, err
	}
	return j.History[len(j.History)-1], nil
}
