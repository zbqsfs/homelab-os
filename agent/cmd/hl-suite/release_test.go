package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

func TestManifestRequiresCompleteReviewedPrograms(t *testing.T) {
	for _, input := range []string{"", "{}", "null", "[]", "invalid"} {
		refuse(t, func() { readSpec(input) })
	}
	s := fixture("new")
	readSpec(string(encoded(s)))
	for _, damage := range []func(*Spec){
		func(s *Spec) { s.Fixture = true },
		func(s *Spec) { delete(s.Files, "reader/hl-ha-read") },
		func(s *Spec) { s.Files["gateway/bundle/extra"] = File{sum(nil), 0600} },
		func(s *Spec) { s.Files["secret"] = File{sum(nil), 0600} },
		func(s *Spec) { s.Files["gateway/../foreign"] = File{sum(nil), 0600} },
		func(s *Spec) { s.Files["gateway/homelab"] = File{"", 0700} },
		func(s *Spec) { s.New.Template = "changed" },
		func(s *Spec) { s.New.Assets["dist/index.html"] = sum(nil) },
		func(s *Spec) { s.Previous.Kit = "" },
		func(s *Spec) { s.Previous.New.ID = sum(nil) },
		func(s *Spec) { s.Previous.New.Template += "changed" },
		func(s *Spec) { delete(s.Previous.Files, "controller/hl-mihomo-read") },
	} {
		s := loaded().spec
		damage(&s)
		refuse(t, func() { readSpec(string(encoded(s))) })
	}
}

func TestOwnershipRequiredEvenWithMatchingCore(t *testing.T) {
	e := loaded()
	e.args.Action = "upgrade"
	e.identity = sum([]byte("identity"))
	e.legacy = sum([]byte("legacy identity"))
	old := e.bind()
	old.Kit = e.spec.Previous.Kit
	oldReceipt := Receipt{Bind: old, Extensions: e.legacy}
	data := encoded(oldReceipt)
	if bytes.Contains(data, []byte("Version")) {
		t.Fatal("legacy schema")
	}
	e.matchOwner(e.readOwner(data))
	v2 := Receipt{Bind: old, Extensions: e.identity, Version: 2}
	e.matchOwner(e.readOwner(encoded(v2)))
	for _, mutate := range []func(*Receipt){
		func(r *Receipt) { r.Machine = "unknown" },
		func(r *Receipt) { r.Device = "invalid" },
		func(r *Receipt) { r.Kit = sum(nil) },
		func(r *Receipt) { r.Version = 3 },
		func(r *Receipt) { r.Extensions = sum(nil) },
	} {
		r := oldReceipt
		mutate(&r)
		refuse(t, func() { e.matchOwner(e.readOwner(encoded(r))) })
	}
	noPrevious := e
	noPrevious.spec.Previous = nil
	refuse(t, func() { noPrevious.readOwner(data) })
	e.spec.Old = e.spec.New
	e.spec.Previous.New = e.spec.New
	snap := Snapshot{Bind: e.bind(), Phase: "installed", Release: e.spec.New.ID, InstalledKit: old.Kit, Owner: hash(v2)}
	plan := e.plan(snap, Intent{}, false)
	if !slices.Contains(plan.Changes, "preserve same-version observer and registration") {
		t.Fatal("same-version upgrade")
	}
	snap.InstalledKit = e.kit
	refuse(t, func() { e.plan(snap, Intent{}, false) })
	snap.InstalledKit = old.Kit
	snap.Owner = ""
	refuse(t, func() { e.plan(snap, Intent{}, false) })
}

func TestOnlyMatchedHelperReplaced(t *testing.T) {
	e := loaded()
	e.old = true
	for _, name := range []string{"controller/hl-mihomo-read", "inputs/hl-inputs", "reader/hl-ha-read", "startup/homelab-collect"} {
		old, next := e.spec.Previous.Files[name].Hash, e.spec.Files[name].Hash
		if !e.allowedCode(name, old) || e.allowedCode(name, next) || e.allowedCode(name, sum(nil)) {
			t.Fatal("unbound code")
		}
		e.upgrading = true
		if !e.allowedCode(name, old) || !e.allowedCode(name, next) || e.allowedCode(name, sum(nil)) {
			t.Fatal("resume")
		}
		e.upgrading = false
	}
	path := join(private(t), "program")
	create(path, []byte("old"), 0700)
	refuse(t, func() { replaceKnown(path, sum(nil), []byte("next"), 0700) })
	if checksum(path, 0700) != sum([]byte("old")) {
		t.Fatal("replaced unknown")
	}
	replaceKnown(path, sum([]byte("old")), []byte("next"), 0700)
	if checksum(path, 0700) != sum([]byte("next")) {
		t.Fatal("upgrade")
	}
}

func TestDeviceAndObserverPolicy(t *testing.T) {
	site := encoded(map[string]any{"storageMounts": map[string]string{"primaryMount": vol, "routerDataDir": app, "primaryBlockDev": dev}})
	for _, cfg := range []string{`{"mode":"observe","version":1}`, `{"mode":"observe","version":1,"sources":{}}`, `{"mode":"observe","version":1,"sources":{"wan":{}}}`} {
		checkSite(site, []byte(cfg), dev)
		refuse(t, func() { checkSite(site, []byte(cfg), dev+"bad") })
		refuse(t, func() { checkSite(bytes.Replace(site, []byte(app), []byte("/moved"), 1), []byte(cfg), dev) })
	}
	for _, cfg := range []string{`{"mode":"observe","version":1,"sources":{"wan":{},"ha":{}}}`, `{"mode":"probe","version":1}`, `{"mode":"observe","version":2}`} {
		refuse(t, func() { checkSite(site, []byte(cfg), dev) })
	}
}

func TestRecognizedSettingsAndProcd(t *testing.T) {
	for dir, opts := range map[string][]string{"hl-mihomo-read": {"endpoint.json"}, "hl-inputs": {"home.pem", "pve.pem", "nas.pem", "pve.ticket", "nas.ticket"}, "hl-ha-read": {"ca.pem"}} {
		for _, n := range opts {
			if !option(dir, n) {
				t.Fatal("missing option", n)
			}
		}
		for _, n := range []string{"unknown", "../ca.pem", "profile", "foreign.seed", "private.key", "test.ticket", "home.ticket"} {
			if option(dir, n) {
				t.Fatal("unknown option", n)
			}
		}
	}
	if privateSize("ha.seed") != 32 || privateSize("ticket") != 49 || privateSize("pve.ticket") != 48 {
		t.Fatal("credential metadata")
	}
	p := servicePIDs("homelab-collect", []byte(`{"homelab-collect":{"instances":{"mihomo":{"running":true,"pid":55},"ha":{"running":true,"pid":56},"inputs":{"running":true,"pid":57}}}}`), false)
	if !p.matches(enabled("enabled 3", true)) || p.matches(enabled("disabled", false)) {
		t.Fatal("service set")
	}
	refuse(t, func() { enabled("enabled 0", true) })
	refuse(t, func() {
		servicePIDs("homelab-collect", []byte(`{"homelab-collect":{"instances":{"mihomo":{"running":true,"pid":55},"inputs":{"running":true,"pid":55}}}}`), false)
	})
}

func TestNoPrivateContentsInPlan(t *testing.T) {
	e := loaded()
	e.args.Action = "uninstall"
	snap := Snapshot{Bind: e.bind(), Release: e.spec.New.ID, InstalledKit: e.kit, Phase: "installed", Config: "private-sentinel", Extensions: "opaque-sentinel", Owner: sum(nil)}
	a := e.plan(snap, Intent{}, false)
	if strings.Contains(string(encoded(a)), "sentinel") {
		t.Fatal("private value in output")
	}
	snap.Extensions += "changed"
	if e.plan(snap, Intent{}, false).Digest == a.Digest {
		t.Fatal("settings not pinned")
	}
}

func TestCoreRecordMatchesCommittedState(t *testing.T) {
	state := []byte(`{"phase":"installed"}`)
	checkCommit(state, []byte(`{"operation":"trial-install","after":{"phase":"installed"}}`))
	for _, bad := range []string{`{}`, `{"operation":"trial-install","after":{"phase":"retained"}}`, `{"operation":"install","after":{"phase":"installed"}}`} {
		refuse(t, func() { checkCommit(state, []byte(bad)) })
	}
}
