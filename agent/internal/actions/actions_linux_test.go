package actions

import (
	"context"
	"encoding/json"
	"errors"
	"golang.org/x/sys/unix"
	"homelab-agent/internal/managed"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type fake struct {
	state         string
	writes, reads int
	failure       error
	hook          func()
}

func (d *fake) Allows(s string) bool { return s == "on" || s == "off" }
func (d *fake) State(context.Context) (string, error) {
	d.reads++
	if d.hook != nil {
		d.hook()
	}
	return d.state, nil
}
func (d *fake) Change(ctx context.Context, before, after string) error {
	d.writes++
	if d.failure != nil {
		return d.failure
	}
	if d.state != before {
		return managed.ErrConflict
	}
	d.state = after
	return nil
}
func TestOperator(t *testing.T) {
	for _, what := range []string{"verified", "replay", "revoked", "wrong-name", "wrong-value", "wrong-token", "expired", "clock", "drift", "conflict", "uncertain", "disk", "damaged", "busy", "perms", "symlink", "protected", "no-grant"} {
		t.Run(what, func(t *testing.T) {
			now := time.Unix(1767225600, 0)
			dir := t.TempDir()
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			p := Policy{Version: 1, Enabled: what != "no-grant", Expires: now.Add(time.Hour), Targets: map[string]managed.Target{"lamp": {Kind: "ha", ID: "light.fixture", Host: "source.example", Address: "192.0.2.18", Port: 443, Credential: "HL_MANAGED_HA_TOKEN"}}}
			p.Protected = map[string][]string{"ha": {"switch.critical"}}
			if what == "protected" {
				p.Protected = map[string][]string{"ha": {"light.fixture"}}
			}
			raw, _ := json.Marshal(p)
			path := filepath.Join(dir, "operations.json")
			must := func(e error) {
				t.Helper()
				if e != nil {
					t.Fatal(e)
				}
			}
			must(os.WriteFile(path, raw, 0600))
			d := &fake{state: "off"}
			r := runner{now: func() time.Time { return now }, adapter: func(managed.Target) driver { return d }}
			req := Request{Dir: dir, Op: "plan", Target: "lamp", Value: "on"}
			run := func() (any, error) { return r.run(t.Context(), req) }
			switch what {
			case "perms":
				must(os.Chmod(path, 0644))
			case "symlink":
				must(os.Rename(path, path+".old"))
				must(os.Symlink(path+".old", path))
			case "busy":
				f, err := os.Open(dir)
				must(err)
				defer f.Close()
				must(unix.Flock(int(f.Fd()), unix.LOCK_EX))
			case "damaged":
				must(os.WriteFile(filepath.Join(dir, "operations-state.json"), []byte("{"), 0600))
			}
			out, err := run()
			switch what {
			case "protected", "no-grant", "busy", "perms", "symlink", "damaged":
				if err == nil || d.reads != 0 {
					t.Fatal("unsafe grant", err)
				}
				return
			}
			must(err)
			plan := out.(Plan)
			if plan.Before != "off" || plan.After != "on" || d.writes != 0 {
				t.Fatal(plan)
			}
			req.Op = "apply"
			req.Confirm = plan.Token
			switch what {
			case "revoked":
				d.hook = func() { must(os.WriteFile(path, []byte("{}"), 0600)) }
			case "wrong-name":
				req.Target = "other"
			case "wrong-value":
				req.Value = "off"
			case "wrong-token":
				req.Confirm = "wrong"
			case "expired":
				now = now.Add(2 * time.Minute)
			case "clock":
				now = now.Add(-time.Second)
			case "drift":
				d.state = "on"
			case "disk":
				d.hook = func() {
					p := filepath.Join(dir, "operations-state.json")
					must(os.Rename(p, p+".old"))
					must(os.Mkdir(p, 0700))
				}
			case "conflict":
				d.failure = managed.ErrConflict
			case "uncertain":
				d.failure = managed.ErrUncertain
			}
			v, err := run()
			switch what {
			case "verified", "replay":
				must(err)
				if d.state != "on" || v.(Event).Result != "verified" {
					t.Fatal(v)
				}
				_, err = run()
				if err == nil || d.writes != 1 {
					t.Fatal("replayed")
				}
				req.Op = "undo-plan"
				req.Value = ""
				out, err = run()
				must(err)
				req.Op = "apply"
				req.Value = "off"
				req.Confirm = out.(Plan).Token
				_, err = run()
				must(err)
				if d.state != "off" || d.writes != 2 {
					t.Fatal("undo")
				}
			case "uncertain":
				if !errors.Is(err, ErrPending) {
					t.Fatal(err)
				}
				_, err = run()
				if !errors.Is(err, ErrPending) || d.writes != 1 {
					t.Fatal("blind retry")
				}
				req.Op = "acknowledge"
				req.Value = "reviewed-in-native-console"
				v, err = run()
				must(err)
				if v.(Event).Result != "manual-review" {
					t.Fatal(v)
				}
			case "conflict":
				if !errors.Is(err, managed.ErrConflict) || d.state != "off" {
					t.Fatal(err)
				}
			default:
				if err == nil || d.writes != 0 {
					t.Fatal("unexpected write", err)
				}
			}
		})
	}
}
