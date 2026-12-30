package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

const (
	vol       = "/mnt/hl-data"
	app       = vol + "/apps/hl-home"
	book      = vol + "/.homelab-lifecycle"
	suite     = vol + "/.homelab-suite"
	active    = book + "/boot-registration.json"
	pending   = suite + "/pending.json"
	owner     = suite + "/owner.json"
	inbox     = "/tmp/hl-collector"
	core      = "/etc/init.d/homelab-observe"
	collector = "/etc/init.d/homelab-collect"
)

type File struct {
	Hash string
	Mode os.FileMode
}
type Release struct {
	ID       string
	Assets   map[string]string
	Template string
}
type Spec struct {
	Fixture  bool
	New      Release
	Previous *Previous
	Old      Release `json:"-"`
	Archive  string
	Files    map[string]File
}
type Previous struct {
	Kit, Archive string
	New          Release
	Files        map[string]File
}
type Bind struct{ Device, Machine, Kit string }
type Args struct{ Cmd, Action, Device, Config, Confirm string }
type State struct {
	Phase, Release, Revision string
	Manual                   bool
}
type Snapshot struct {
	Bind
	Phase, Release, Revision, Owner, Journal, Profile, Extensions, Service, Config, Instance, Boot string
	InstalledKit                                                                                   string
	Registered                                                                                     bool
	Running                                                                                        bool
}
type Plan struct {
	Action  string   `json:"action"`
	Phase   string   `json:"phase"`
	Running bool     `json:"running"`
	Changes []string `json:"changes"`
	Digest  string   `json:"planDigest"`
}
type Intent struct {
	Bind
	Action, Start, Config, Profile, Extensions, BeforeOwner string
}
type Receipt struct {
	Bind
	Extensions string
	Version    int `json:",omitempty"`
}
type Engine struct {
	args                     Args
	base, machine, kit, boot string
	spec                     Spec
	dataDev                  uint64
	old, upgrading, removing bool
	identity, legacy         string
	wanted                   []string
}

var hex64 = regexp.MustCompile("^[0-9a-f]{64}$")
var rev32 = regexp.MustCompile("^[0-9a-f]{32}$")
var devRE = regexp.MustCompile("^/dev/disk/by-uuid/[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$")
var safePath = regexp.MustCompile("^/[a-zA-Z0-9./_-]+$")
var actions = []string{"install", "upgrade", "uninstall", "resume"}

type fault string

func need(ok bool, name string) {
	if !ok {
		panic(fault(name))
	}
}
func encoded(v any) []byte { b, e := json.Marshal(v); need(e == nil, "encoding"); return b }
func decoded(b []byte, v any) {
	d := json.NewDecoder(bytes.NewReader(b))
	need(d.Decode(v) == nil && d.Decode(&struct{}{}) == io.EOF, "invalid-json")
}
func printJSON(v any)         { fmt.Println(string(encoded(v))) }
func sum(b []byte) string     { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
func hash(v any) string       { return sum(encoded(v)) }
func join(d, n string) string { return filepath.Join(d, n) }
func trim(b []byte) string    { return strings.TrimSpace(string(b)) }
func text(p string) string {
	b, e := os.ReadFile(p)
	need(e == nil, "unavailable-metadata")
	return trim(b)
}
func run(label, prog string, args ...string) []byte {
	ctx, cancel := context.WithTimeout(context.Background(), 65*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, prog, args...)
	cmd.Dir = filepath.Dir(prog)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "HOME=/root"}
	b, err := cmd.Output()
	need(err == nil && len(b) < 2<<20, label)
	return b
}
func parse(v []string) Args {
	var a Args
	need(len(v) > 0, "usage")
	a.Cmd = v[0]
	v = v[1:]
	if a.Cmd != "verify" {
		need((a.Cmd == "plan" || a.Cmd == "apply") && len(v) > 0 && slices.Contains(actions, v[0]), "usage")
		a.Action = v[0]
		v = v[1:]
	}
	fs := flag.NewFlagSet("", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&a.Device, "device", "", "")
	if a.Action == "install" || a.Action == "resume" {
		fs.StringVar(&a.Config, "config", "", "")
	}
	if a.Cmd == "apply" {
		fs.StringVar(&a.Confirm, "confirm-plan", "", "")
	}
	for _, x := range v {
		need(x != "" && !strings.Contains(x, "=") && !strings.HasPrefix(x, "--"), "arguments")
	}
	need(fs.Parse(v) == nil && fs.NArg() == 0 && fs.NFlag()*2 == len(v) && devRE.MatchString(a.Device), "arguments")
	need(a.Cmd != "apply" || hex64.MatchString(a.Confirm), "confirmation")
	if a.Config != "" {
		need(safePath.MatchString(a.Config) && filepath.Clean(a.Config) == a.Config && a.Config != "/", "configuration-path")
	}
	return a
}
func (e *Engine) bind() Bind      { return Bind{e.args.Device, e.machine, e.kit} }
func (e *Engine) gateway() string { return join(e.base, "gateway/homelab") }
func main() {
	defer func() {
		if v := recover(); v != nil {
			label := "unexpected"
			if b, ok := v.(fault); ok {
				label = string(b)
			}
			fmt.Fprintln(os.Stderr, "BLOCK "+label)
			os.Exit(2)
		}
	}()
	a := parse(os.Args[1:])
	need(runtime.GOOS == "linux" && runtime.GOARCH == "amd64" && os.Geteuid() == 0, "platform")
	secure()
	spec := readSpec(pinned)
	exe, err := os.Executable()
	need(err == nil && filepath.Base(exe) == "hl-suite", "executable")
	e := Engine{args: a, spec: spec, base: filepath.Dir(exe), kit: sum([]byte(pinned))}
	machine := strings.ToLower(text("/sys/class/dmi/id/product_uuid"))
	need(devRE.MatchString("/dev/disk/by-uuid/"+machine), "machine-uuid")
	e.machine = sum([]byte(machine))
	e.boot = sum([]byte(text("/proc/sys/kernel/random/boot_id")))
	e.dataDev = mountGuard(a.Device)
	lock := lockApps()
	defer lock.Close()
	e.checkKit()
	snap, origin, dirty := e.inspect()
	if a.Cmd == "verify" {
		need(!dirty, "pending-resume-required")
		e.verify(snap)
		printJSON(map[string]any{"phase": snap.Phase, "release": snap.Release, "running": snap.Running, "kit": snap.InstalledKit, "bootRegistered": snap.Registered, "verified": true})
		return
	}
	plan := e.plan(snap, origin, dirty)
	if a.Cmd == "plan" {
		printJSON(plan)
		return
	}
	need(a.Confirm == plan.Digest, "stale-plan")
	e.apply(snap, origin, dirty)
	after, _, dirty := e.inspect()
	need(!dirty, "incomplete")
	e.verify(after)
	printJSON(map[string]any{"phase": after.Phase, "running": after.Running, "release": after.Release, "kit": after.InstalledKit, "bootRegistered": after.Registered, "preserved": true, "verified": true})
}
