package main

import (
	"os"
	"slices"
	"strings"
	"testing"
)

const dev = "/dev/disk/by-uuid/12345678-0000-0000-0000-123456789012"

func refuse(t *testing.T, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if _, ok := r.(fault); !ok {
			t.Fatalf("expected safe rejection, got %v", r)
		}
	}()
	fn()
}
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func loaded() Engine {
	p := fixture("previous")
	s := fixture("current")
	s.Previous = &Previous{Kit: hash(p), Archive: p.Archive, New: p.New, Files: p.Files}
	raw := string(encoded(s))
	return Engine{args: Args{Device: dev}, spec: readSpec(raw), kit: sum([]byte(raw)), machine: sum([]byte("machine"))}
}
func private(t *testing.T) string { p := t.TempDir(); must(t, os.Chmod(p, 0700)); return p }
func TestSyntax(t *testing.T) {
	for _, s := range []string{"plan upgrade", "plan uninstall", "plan install", "plan resume", "verify", "apply upgrade -confirm-plan " + sum(nil), "plan install -config /tmp/abc"} {
		parse(strings.Fields(s + " -device " + dev))
	}
	for _, s := range []string{"", "plan purge", "apply install", "install", "plan upgrade -config /tmp/prod", "plan install -config /tmp/../external", "plan install -config relative", "plan upgrade -device " + dev, "verify --fake", "apply upgrade -confirm-plan abc", "plan resume -confirm-plan " + sum(nil), "verify -device /dev/sda"} {
		refuse(t, func() { parse(strings.Fields(s + " -device " + dev)) })
	}
}
func TestPlanBindsOperationsStateAndConfirmation(t *testing.T) {
	e := loaded()
	e.args.Action = "upgrade"
	s := Snapshot{Owner: sum(nil), InstalledKit: e.spec.Previous.Kit, Bind: Bind{dev, sum([]byte("machine")), sum([]byte("kit"))}, Phase: "installed", Release: e.spec.Old.ID, Running: true, Registered: true}
	baseline := e.plan(s, Intent{}, false).Digest
	for _, fn := range []func(*Snapshot){
		func(a *Snapshot) { a.Device += "b" }, func(a *Snapshot) { a.Profile += "p" }, func(a *Snapshot) { a.Revision += "x" }, func(a *Snapshot) { a.Extensions += "x" }, func(a *Snapshot) { a.Service += "x" }, func(a *Snapshot) { a.Running = false }, func(a *Snapshot) { a.Boot = "x" }, func(a *Snapshot) { a.Instance = "x" }, func(a *Snapshot) { a.Kit = "x" }, func(a *Snapshot) { a.Machine = "x" }} {
		c := s
		fn(&c)
		if e.plan(c, Intent{}, false).Digest == baseline {
			t.Fatal("replayed plan")
		}
	}
	refuse(t, func() { e.plan(s, Intent{}, true) })
	e.args.Action = "install"
	refuse(t, func() { e.plan(s, Intent{}, false) })
	s.Phase = "retained"
	s.InstalledKit = e.kit
	e.plan(s, Intent{}, false)
	s.Config = "replacement"
	refuse(t, func() { e.plan(s, Intent{}, false) })
	e.args.Action = "resume"
	refuse(t, func() { e.plan(s, Intent{}, false) })
	if e.plan(s, Intent{Action: "install"}, true).Digest == e.plan(s, Intent{Action: "uninstall"}, true).Digest {
		t.Fatal("ambiguous recovery")
	}
}
func TestCoreChangeAllowlist(t *testing.T) {
	e := loaded()
	if hash(e.spec.Old.Assets) != e.spec.Old.ID || hash(e.spec.New.Assets) != e.spec.New.ID {
		t.Fatal("mismatched bundle")
	}
	for _, tc := range []struct{ op, pre, post string }{{"install", "clean", "installed"}, {"install", "retained", "installed"}, {"upgrade", "installed", "installed"}, {"register", "installed", "installed"}, {"unregister", "installed", "installed"}, {"disable", "installed", "disabled"}, {"uninstall", "disabled", "retained"}} {
		s := State{Phase: tc.pre, Revision: strings.Repeat("a", 32), Release: e.spec.New.ID}
		if tc.op == "upgrade" {
			s.Release = e.spec.Old.ID
		}
		if tc.pre == "clean" {
			s.Revision = ""
			s.Release = ""
		}
		p := Report{Device: dev, Phase: tc.pre, TargetPhase: tc.post, Revision: s.Revision, Release: s.Release, TargetRelease: e.spec.New.ID, PlanDigest: sum(nil), BootRegistered: tc.op == "unregister", Changes: expectedChanges(tc.op, s, e.spec)}
		if tc.pre == "clean" && len(p.Changes) != len(e.spec.New.Assets)+4 {
			t.Fatal("fresh files")
		}
		e.checkPlan(tc.op, s, p)
		for _, fn := range []func(*Report){
			func(r *Report) { r.Device += "x" }, func(r *Report) { r.Phase = "unknown" }, func(r *Report) { r.TargetPhase = "unknown" }, func(r *Report) { r.Pending = true }, func(r *Report) { r.PlanDigest = "1" }, func(r *Report) { r.Revision += "x" }, func(r *Report) { r.Release += "x" }, func(r *Report) { r.TargetRelease += "x" }, func(r *Report) { r.BootRegistered = !r.BootRegistered }, func(r *Report) { r.Blockers = []string{"error"} }, func(r *Report) { r.Changes = append(r.Changes, "remove /unsafe") }, func(r *Report) { r.Changes = r.Changes[1:] }, func(r *Report) { r.Changes = append(r.Changes, r.Changes[0]) }} {
			c := p
			c.Changes = slices.Clone(p.Changes)
			fn(&c)
			refuse(t, func() { e.checkPlan(tc.op, s, c) })
		}
	}
}
func TestPrivateTreeAndSafeMutations(t *testing.T) {
	d := private(t)
	p := join(d, "owned")
	create(p, []byte("owned"), 0600)
	h := sum([]byte("owned"))
	verify := func() { checkTree(d, map[string]File{"owned": {h, 0600}}) }
	verify()
	refuse(t, func() { create(p, nil, 0700) })
	refuse(t, func() { removeKnown(p, sum(nil), 0600) })
	other := join(d, "other")
	create(other, nil, 0600)
	refuse(t, verify)
	refuse(t, func() { renameFresh(other, p) })
	removeKnown(other, sum(nil), 0600)
	must(t, os.Link(p, join(private(t), "linked")))
	refuse(t, verify)
	s := private(t)
	must(t, os.Symlink(p, join(s, "linked")))
	refuse(t, func() { metadata(join(s, "linked"), 0600) })
	for _, bad := range []string{".", "../x", "x/../p", "/x", ""} {
		refuse(t, func() { checkTree(s, map[string]File{bad: {h, 0600}}) })
	}
	d = private(t)
	p = join(d, "owned")
	create(p, []byte("owned"), 0700)
	refuse(t, verify)
	must(t, os.Chmod(p, 0600))
	verify()
	must(t, os.WriteFile(p, []byte("tampered"), 0600))
	refuse(t, verify)
	refuse(t, func() { removeKnown(p, h, 0600) })
}
func TestReadOnlyRetentionAndInterruptedReplay(t *testing.T) {
	for d, path := range helpers {
		e := loaded()
		e.base = private(t)
		mkdir(join(e.base, strings.Split(path, "/")[0]))
		blob := []byte("synthetic-test-binary")
		e.spec.Files[path] = File{sum(blob), 0700}
		create(join(e.base, path), blob, 0700)
		root := private(t)
		p := join(root, d)
		secret := join(root, "keep.seed")
		create(secret, []byte("synthetic"), 0600)
		h := checksum(secret, 0600)
		e.helper(false, root, d)
		e.helper(false, root, d)
		e.helper(true, root, d)
		e.helper(true, root, d)
		if !absent(p) || checksum(secret, 0600) != h {
			t.Fatal("retention")
		}
		e.helper(false, root, d)
		if checksum(p, 0700) != sum(blob) || checksum(secret, 0600) != h {
			t.Fatal("failed replay")
		}
		must(t, os.WriteFile(p, []byte("foreign"), 0700))
		refuse(t, func() { e.helper(true, root, d) })
		refuse(t, func() { e.helper(false, root, d) })
		if absent(p) || checksum(secret, 0600) != h {
			t.Fatal("removed foreign content")
		}
	}
}
func TestReaderBinding(t *testing.T) {
	m := Manifest{true, map[string]string{}, sum(nil), 1}
	for _, id := range roles {
		m.Keys[id] = sum([]byte(id))
	}
	good := append(encoded(m), '\n')
	validateManifest(good, m.Machine)
	for _, b := range [][]byte{good[:len(good)-1], append(good, ' '), nil, []byte("{}")} {
		refuse(t, func() { validateManifest(b, m.Machine) })
	}
	refuse(t, func() { validateManifest(good, "different-machine") })
	m.Keys["ac"] = m.Keys["ha"]
	refuse(t, func() { validateManifest(append(encoded(m), '\n'), m.Machine) })
}
func TestProcdRunningStoppedAndForeign(t *testing.T) {
	const key = "homelab-collect"
	parse := func(inner string) int {
		return servicePIDs(key, []byte("{\"homelab-collect\":{\"instances\":{"+inner+"}}}"), false)["mihomo"]
	}
	if parse("") != 0 || parse("\"mihomo\":{\"running\":false}") != 0 || parse("\"mihomo\":{\"running\":true,\"pid\":420}") != 420 {
		t.Fatal("status")
	}
	for _, s := range []string{"\"unknown\":{\"running\":true,\"pid\":100}", "\"mihomo\":{\"running\":true}", "\"mihomo\":{\"running\":1,\"pid\":100}"} {
		refuse(t, func() { parse(s) })
	}
}

func TestStickyOnlyOnTrustedMountParents(t *testing.T) {
	for _, d := range []string{"/mnt", "/tmp", "/mnt/hl-data", "/tmp/hl-collector", "/etc/init.d", "/other"} {
		if !safeDirectory(d, os.ModeDir|0700) {
			t.Fatal("private directory")
		}
		if safeDirectory(d, os.ModeDir|os.ModeSticky|0777) != (d == "/mnt" || d == "/tmp") {
			t.Fatal("sticky allowance", d)
		}
		for _, mode := range []os.FileMode{0777, 0775, os.ModeSetgid | 0700, os.ModeSticky | 0775, os.ModeSticky | 0700, os.ModeSetuid | os.ModeSticky | 0777} {
			if safeDirectory(d, os.ModeDir|mode) {
				t.Fatal("untrusted mode", mode)
			}
		}
	}
}

func fixture(version string) Spec {
	files := map[string]File{}
	for path, m := range map[string]os.FileMode{
		"gateway/homelab": 0700, "gateway/hlctl": 0700, "startup/homelab-collect": 0700, "reader/endpoint.example.json": 0600, "inputs/endpoint.example.json": 0600,
		"gateway/bundle/homelab-observe": 0700, "gateway/bundle/dist/index.html": 0600,
	} {
		files[path] = File{sum([]byte(version + path)), m}
	}
	for _, path := range helpers {
		files[path] = File{sum([]byte(version + path)), 0700}
	}
	tpl := "@OBSERVER_UUID@ @OBSERVER_SHA256@"
	files["gateway/examples/homelab-observe.init.example"] = File{sum([]byte(tpl)), 0600}
	assets := map[string]string{}
	for k, v := range files {
		if name, ok := strings.CutPrefix(k, "gateway/bundle/"); ok {
			assets[name] = v.Hash
		}
	}
	return Spec{New: Release{hash(assets), assets, tpl}, Files: files, Archive: sum([]byte(version))}
}
