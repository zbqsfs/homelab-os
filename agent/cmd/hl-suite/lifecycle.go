package main

import (
	"fmt"
	"os"
	"slices"
)

type Report struct {
	Device, Phase, TargetPhase, Release, TargetRelease, Revision, PlanDigest string
	BootRegistered, Pending                                                  bool
	Changes, Blockers                                                        []string
}

func expectedChanges(op string, s State, spec Spec) []string {
	changes := []string{"preserve " + book + " (private audit and backup)"}
	switch op {
	case "register", "unregister":
		verb := "remove "
		changes = []string{verb + active}
		if op == "register" {
			verb = "write "
			changes = []string{"record " + active}
		}
		for _, p := range append([]string{core}, mainLinks...) {
			changes = append(changes, verb+p)
		}
	case "disable":
		changes = append(changes, "write "+app+"/homelab-observe")
	case "install", "upgrade", "uninstall":
		old, new := map[string]string{}, spec.New.Assets
		if op == "upgrade" {
			old = spec.Old.Assets
		}
		if op == "uninstall" {
			old = spec.New.Assets
			new = map[string]string{}
		}
		if op == "install" && s.Phase == "clean" {
			for _, name := range []string{"auth.json", "site.json", "observe.json"} {
				changes = append(changes, "write "+app+"/"+name)
			}
		}
		for p, h := range new {
			if old[p] != h {
				changes = append(changes, "write "+app+"/"+p)
			}
		}
		for p := range old {
			if _, ok := new[p]; !ok {
				changes = append(changes, "remove "+app+"/"+p)
			}
		}
	default:
		need(false, "unsupported-operation")
	}
	slices.Sort(changes)
	return changes
}
func (e *Engine) live(label string, args ...string) Report {
	b := run("core-"+label, e.gateway(), append([]string{"live"}, args...)...)
	var r Report
	decoded(b, &r)
	need(!r.Pending && len(r.Blockers) == 0 && r.Device == e.args.Device, "host-blocked")
	return r
}
func (e *Engine) checkPlan(op string, s State, p Report) {
	need(p.Phase == s.Phase && p.Revision == s.Revision && p.Release == s.Release && p.BootRegistered == (op == "unregister"), "core-state-drift")
	need(!p.Pending && len(p.Blockers) == 0 && p.Device == e.args.Device && hex64.MatchString(p.PlanDigest), "core-plan-header")
	phase := "installed"
	release := e.spec.New.ID
	if op == "disable" {
		phase = "disabled"
	}
	if op == "uninstall" {
		phase = "retained"
	}
	if op == "unregister" {
		release = s.Release
	}
	need(p.TargetPhase == phase && p.TargetRelease == release, "core-plan-target")
	got := slices.Clone(p.Changes)
	slices.Sort(got)
	need(slices.Equal(got, expectedChanges(op, s, e.spec)), "core-plan-allowlist-"+op)
}
func (e *Engine) verifyCore(s State, on bool) {
	r := e.live("verify", "verify", "-device", e.args.Device)
	need(r.Phase == s.Phase && r.Revision == s.Revision && r.Release == s.Release && r.BootRegistered == on, "core-verify")
}
func (e *Engine) preplan(op string, s State) (Report, []string) {
	args := []string{op, "-device", e.args.Device}
	if s.Phase == "clean" {
		need(op == "install" && e.args.Config != "", "new-configuration")
		args = append(args, "-config", e.args.Config)
	}
	p := e.live("plan-"+op, append([]string{"plan"}, args...)...)
	e.checkPlan(op, s, p)
	if op == "uninstall" {
		args = append(args, "-keep-data")
	}
	return p, append(args, "-confirm-plan", p.PlanDigest)
}
func (e *Engine) mutate(op string, s State, profile, db string) State {
	need(mountGuard(e.args.Device) == e.dataDev, "volume-drift")
	need(!observerListener(), "service-active")
	p, args := e.preplan(op, s)
	need(e.history() == db, "history-drift")
	if s.Phase != "clean" {
		need(e.profile(app) == profile, "configuration-drift")
	}
	run("core-apply-"+op, e.gateway(), append([]string{"live"}, args...)...)
	next := e.state()
	need(next.Release == p.TargetRelease && next.Phase == p.TargetPhase, "postcondition")
	need((next.Revision == s.Revision) == (op == "register" || op == "unregister"), "core-revision")
	need(e.registered(next) == (op == "register"), "registration-after")
	e.verifyCore(next, op == "register")
	need(e.profile(app) == profile && e.history() == db, "retained-bytes-"+op)
	fmt.Fprintln(os.Stderr, "OK verified-"+op)
	return next
}
func (e *Engine) inspect() (Snapshot, Intent, bool) {
	var tx Intent
	var owned Receipt
	snap := Snapshot{Bind: e.bind(), Boot: e.boot}
	e.old, e.upgrading = false, false
	bootCheck()
	if !absent(suite) {
		folder(suite, true)
		for _, file := range names(suite) {
			need(file == "pending.json" || file == "owner.json" || slices.Contains(folders, file), "unowned-suite-entry")
		}
		if !absent(owner) {
			data := read(owner, 0600, 8192)
			owned = e.readOwner(data)
			e.old = e.prior(owned.Kit)
			snap.InstalledKit = owned.Kit
			snap.Owner = sum(data)
		}
		if !absent(pending) {
			data := read(pending, 0600, 8192)
			decoded(data, &tx)
			need(string(encoded(tx)) == string(data) && tx.Bind == e.bind() && slices.Contains([]string{"install", "upgrade", "uninstall"}, tx.Action), "journal-identity")
			snap.Journal = sum(data)
		}
		need(snap.Owner != "" || snap.Journal != "", "unknown-suite-root")
	}
	dirty := snap.Journal != ""
	e.upgrading = dirty && tx.Action == "upgrade"
	e.removing = tx.Action == "uninstall" || (!dirty && e.args.Action == "uninstall")
	s := e.state()
	snap.Phase, snap.Revision, snap.Release = s.Phase, s.Revision, s.Release
	if s.Phase != "clean" {
		snap.Profile = e.profile(app)
	}
	if e.args.Config != "" {
		e.validateConfig(e.args.Config)
		snap.Config = e.profile(e.args.Config)
	}
	snap.Registered = e.registered(s)
	aux := e.auxStatus()
	publishing := serviceStatus("homelab-collect", true)
	observing := serviceStatus("homelab-observe", true)["observer"]
	snap.Running = observing != 0
	need(snap.Running == observerListener() && (!snap.Running || snap.Registered), "observer-status")
	need(len(publishing) == 0 || aux == 3, "unowned-readers")
	need(noExtraReaders(publishing), "unknown-reader")
	checkInbox(publishing)
	if !dirty {
		need(aux == 0 || aux == 3, "partial-registration")
	}
	partial := dirty && tx.Start == "clean" && snap.Owner == ""
	ext, held := e.inspectExtensions(partial)

	snap.Extensions = ext
	snap.Instance = hash([]any{observing, publishing, aux, held})
	if s.Phase != "clean" {
		snap.Service = checksum(book+"/state.json", 0600)
		if !snap.Running {
			snap.Service += e.history()
		}
		if snap.Registered {
			snap.Service += checksum(active, 0600)
		}
	}
	if snap.Owner != "" {
		e.matchOwner(owned)
	}
	if dirty {
		need(tx.Config == snap.Config && hex64.MatchString(tx.Profile), "resume-configuration")
		switch tx.Action {
		case "upgrade":
			need(e.spec.Previous != nil && tx.Start == "installed" && s.Phase == "installed" && tx.Config == "" && hex64.MatchString(tx.BeforeOwner) && snap.Owner != "" && held == 0, "upgrade-intent")
			if e.old {
				need(tx.BeforeOwner == snap.Owner, "prior-owner-drift")
			} else {
				need(s.Release == e.spec.New.ID, "current-owner-release")
			}
		case "install":
			need(!e.old && ((tx.Start == "clean" && tx.BeforeOwner == "" && tx.Profile == tx.Config && tx.Extensions == "" && held == 0) || (tx.Start == "retained" && tx.Config == "" && snap.Owner != "" && snap.Owner == tx.BeforeOwner)), "install-intent")
		case "uninstall":
			need(!e.old && tx.Start == "installed" && s.Release == e.spec.New.ID && tx.Config == "" && snap.Owner != "" && tx.BeforeOwner == snap.Owner, "uninstall-intent")
		}
		if s.Phase != "clean" {
			need(tx.Profile == snap.Profile, "resume-profile-drift")
		}
		if tx.Start != "clean" {
			need(ext == tx.Extensions && ext != "", "resume-identity")
		}
	} else {
		switch s.Phase {
		case "clean":
			need(ext == "" && snap.Owner == "" && aux == 0 && absent(inbox), "unclean-target")
		case "installed":
			need(snap.Registered && ext != "" && held == 0, "installed-state")
			need(snap.Owner != "" && aux == 3, "missing-ownership")
			need((e.old && s.Release == e.spec.Old.ID) || (!e.old && s.Release == e.spec.New.ID), "owner-release")
		case "retained":
			need(!e.old && s.Release == e.spec.New.ID && held == 4 && snap.Owner != "" && aux == 0 && !snap.Registered, "retained-state")
		default:
			need(false, "unexpected-phase")
		}
	}
	return snap, tx, dirty
}
func (e *Engine) verify(s Snapshot) {
	need(s.Phase != "clean", "not-installed")
	if s.Phase == "installed" {
		need(s.Running && s.Registered, "observer-not-running")
		e.health()
	} else {
		need(!s.Running && !s.Registered && s.Phase == "retained", "uninstall-not-clean")
		e.verifyCore(e.state(), false)
	}
}
func (e *Engine) plan(s Snapshot, tx Intent, dirty bool) Plan {
	requested := e.args.Action
	need((requested == "resume") == dirty, "pending-resume-required")
	op := requested
	if dirty {
		op = tx.Action
	}
	p := Plan{Action: requested, Phase: s.Phase, Running: s.Running}
	if !dirty {
		switch op {
		case "upgrade":
			need(e.prior(s.InstalledKit) && s.Owner != "" && s.Release == e.spec.Old.ID && s.Phase == "installed", "upgrade-requires-predecessor")
		case "install":
			need((s.Phase == "clean" && s.Config != "") || (s.Phase == "retained" && s.Config == "" && s.InstalledKit == e.kit), "install-state")
			if s.Phase == "clean" {
				e.preplan("install", State{Phase: "clean"})
			}
		case "uninstall":
			need(s.Phase == "installed" && s.Release == e.spec.New.ID && s.InstalledKit == e.kit, "removal-requires-current")
		default:
			need(false, "unknown-operation")
		}
	}
	if dirty {
		p.Changes = append(p.Changes, "resume "+op)
	}
	if op == "uninstall" {
		p.Changes = append(p.Changes, "stop readers and observer", "withdraw service scripts and boot links", "disable", "uninstall -keep-data", "remove three pinned reader binaries", "retain four private directories in "+suite)
	} else {
		if op == "upgrade" {
			p.Changes = append(p.Changes, "stop readers and observer", "update collector registration, pinned readers and ownership receipt")
			if e.spec.New.ID == e.spec.Old.ID {
				p.Changes = append(p.Changes, "preserve same-version observer and registration")
			} else {
				p.Changes = append(p.Changes, "unregister and upgrade observer")
			}
		}
		p.Changes = append(p.Changes, op+" "+e.spec.New.ID, "retain or initialize eight local reader identities", "ensure observer and collector registration", "start observer and configured readers")
	}
	p.Changes = append(p.Changes, "preserve existing profile, authentication and history", "no external authorization or network changes")
	p.Digest = hash([]any{"suite-v2", s, tx, p, e.args.Config})
	return p
}
func (e *Engine) apply(s Snapshot, tx Intent, dirty bool) {
	want := s.Profile
	if want == "" {
		want = s.Config
	}
	if !dirty {
		tx = Intent{e.bind(), e.args.Action, s.Phase, s.Config, want, s.Extensions, s.Owner}
		if absent(suite) {
			mkdir(suite)
		}
		create(pending, encoded(tx), 0600)
	}
	need(checksum(pending, 0600) == hash(tx), "pending-replaced")
	st := e.state()
	e.quiesce(st)
	db := e.history()
	if st.Phase != "clean" {
		need(e.profile(app) == want, "profile-while-stopping")
		e.verifyCore(st, e.registered(st))
	}
	if tx.Action == "uninstall" {
		need(st.Release == e.spec.New.ID, "unexpected-uninstall")
		e.auxiliary(false)
		if e.registered(st) {
			st = e.mutate("unregister", st, want, db)
		}
		if st.Phase == "installed" {
			st = e.mutate("disable", st, want, db)
		}
		if st.Phase == "disabled" {
			st = e.mutate("uninstall", st, want, db)
		}
		need(st.Phase == "retained", "not-retained")
		e.relocate(true, tx.Extensions)
		if !absent(inbox) {
			checkInbox(nil)
			need(os.Remove(inbox) == nil, "empty-inbox")
		}
	} else {
		if tx.Action == "upgrade" {
			e.upgrading = true
			e.auxiliary(false)
		}
		if tx.Action == "upgrade" && st.Release != e.spec.New.ID {
			need(st.Release == e.spec.Old.ID, "unknown-upgrade-origin")
			if e.registered(st) {
				st = e.mutate("unregister", st, want, db)
			}
			st = e.mutate("upgrade", st, want, db)
		}
		if tx.Action == "install" && (st.Phase == "clean" || st.Phase == "retained") {
			st = e.mutate("install", st, want, db)
		}
		need(st.Release == e.spec.New.ID && st.Phase == "installed", "unexpected-install")
		if absent(inbox) {
			mkdir(inbox)
		}
		if tx.Action == "upgrade" {
			e.updateHelpers()
			e.old = false
		}
		if tx.Start == "clean" {
			e.provision()
		} else {
			e.relocate(false, tx.Extensions)
		}
		ext, held := e.inspectExtensions(false)
		need(held == 0 && ext != "", "active-readers")
		need(tx.Start == "clean" || ext == tx.Extensions, "configuration-drift")
		claim := Receipt{e.bind(), e.identity, 2}
		if tx.Action == "upgrade" && checksum(owner, 0600) != hash(claim) {
			replaceKnown(owner, tx.BeforeOwner, encoded(claim), 0600)
		}
		if absent(owner) {
			create(owner, encoded(claim), 0600)
		}
		need(checksum(owner, 0600) == hash(claim), "ownership")
		if !e.registered(st) {
			st = e.mutate("register", st, want, db)
		}
		e.auxiliary(true)
	}
	need(e.profile(app) == want && e.history() == db, "stopped-byte-continuity")
	fmt.Fprintln(os.Stderr, "OK stopped-auth-config-history-preserved")
	if tx.Action != "uninstall" {
		e.launch()
		need(e.profile(app) == want, "post-start-profile")
	}

	removeKnown(pending, hash(tx), 0600)
}
