package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"syscall"
)

var six = []string{"ips", "ac", "nav", "status", "pve", "nas"}
var roles = []string{"ips", "ac", "nav", "status", "pve", "nas", "ha", "mihomo"}
var folders = []string{"hl-inputs", "hl-ha-read", "hl-mihomo-read", "hl-collector"}
var helpers = map[string]string{"hl-inputs": "inputs/hl-inputs", "hl-ha-read": "reader/hl-ha-read", "hl-mihomo-read": "controller/hl-mihomo-read"}

type Manifest struct {
	Devices bool              `json:"devices"`
	Keys    map[string]string `json:"keys"`
	Machine string            `json:"machine"`
	Version int               `json:"version"`
}

func reader(name string) string { return vol + "/" + name + "/" + name }
func key(id string, which string) string {
	need(slices.Contains(roles, id) && (which == "init" || which == "public"), "key-request")
	args := []string{which}
	d := "hl-" + id + "-read"
	if slices.Contains(six, id) {
		args = append(args, id)
		d = "hl-inputs"
	}
	value := trim(run("reader-identity", reader(d), args...))
	need(hex64.MatchString(value), "public-key")
	return value
}
func public(machine string) Manifest {
	m := Manifest{true, map[string]string{}, machine, 1}
	for _, id := range roles {
		m.Keys[id] = key(id, "public")
	}
	return m
}
func validateManifest(data []byte, machine string) Manifest {
	var m Manifest
	decoded(data, &m)
	need(m.Machine == machine && m.Version == 1 && m.Devices && len(m.Keys) == 8, "binding")
	canonical := append(encoded(m), '\n')
	need(bytes.Equal(canonical, data), "noncanonical-binding")
	seen := map[string]bool{}
	for _, id := range roles {
		k := m.Keys[id]
		need(hex64.MatchString(k) && !seen[k] && k != strings.Repeat("0", 64), "reader-pairing")
		seen[k] = true
	}
	return m
}
func (e *Engine) required(d string) map[string]File {
	m := map[string]File{}
	if helper, ok := helpers[d]; ok {
		m[d] = e.spec.Files[helper]
	}
	switch d {
	case "hl-collector":
		m["sources.json"] = File{"", 0600}
	case "hl-inputs":
		m["endpoint.json"] = File{"", 0600}
		for _, id := range six {
			m[id+".seed"] = File{"", 0600}
		}
	case "hl-mihomo-read":
		m["mihomo.seed"] = File{"", 0600}
	case "hl-ha-read":
		m["ha.seed"] = File{"", 0600}
		m["ticket"] = File{"", 0600}
		m["endpoint.json"] = File{"", 0600}
	default:
		need(false, "extension-path")
	}
	return m
}

// Optional operator settings are private data, never generated activation,
// and never replaced by upgrades. No other extension paths are adopted.
func option(dir, name string) bool {
	switch dir {
	case "hl-inputs":
		return slices.Contains([]string{"home.pem", "pve.pem", "nas.pem", "pve.ticket", "nas.ticket"}, name)
	case "hl-ha-read":
		return name == "ca.pem"
	case "hl-mihomo-read":
		return name == "endpoint.json"
	}
	return false
}
func privateSize(name string) int64 {
	switch {
	case strings.HasSuffix(name, ".seed"):
		return 32
	case name == "ticket":
		return 49
	case strings.HasSuffix(name, ".ticket"):
		return 48
	}
	return 0
}

// Persist identity separately from mutable, operator-managed settings. Include
// both in every proposed change. Reader binaries are checked independently
// against the current kit or its explicit predecessor on each pass.
func (e *Engine) inspectExtensions(partial bool) (string, int) {
	inventory, identity, legacy := map[string]string{}, map[string]string{}, map[string]string{}
	e.identity, e.legacy, e.wanted = "", "", nil
	observed, retained := 0, 0
	for _, d := range folders {
		p, h := join(vol, d), join(suite, d)
		exists, held := !absent(p), !absent(h)
		need(!exists || !held, "ambiguous-extensions")
		if !exists && !held {
			continue
		}
		if held {
			p = h
			retained++
		}
		observed++
		folder(p, true)
		expected := e.required(d)
		if _, ok := helpers[d]; ok && held {
			if absent(join(p, d)) {
				delete(expected, d)
			} else {
				need(!absent(pending), "reader-remains-in-retention")
			}
		}
		for _, f := range names(p) {
			spec, ok := expected[f]
			if !ok {
				need(!partial && option(d, f), "foreign-extension")
				spec = File{"", 0600}
			}
			delete(expected, f)
			path, k := join(p, f), d+"/"+f
			st := metadata(path, spec.Mode)
			if f == d {
				source := helpers[d]
				digest := checksum(path, 0700)
				need(e.allowedCode(source, digest), "reader-file-drift")
				if e.old {
					legacy[k] = e.spec.Previous.Files[source].Hash
				}
				continue
			}
			if n := privateSize(f); n > 0 {
				need(st.Size() == n, "secret-size")
				inventory[k] = fmt.Sprintf("private:%d:%d:%d", st.Sys().(*syscall.Stat_t).Ino, st.Size(), st.ModTime().UnixNano())
			} else {
				need(st.Size() > 0 && st.Size() <= 16384, "oversized-setting")
				inventory[k] = checksum(path, 0600)
				if d == "hl-collector" {
					validateManifest(read(path, 0600, 8192), e.machine)
				}
				if f == "endpoint.json" {
					need(json.Valid(read(path, 0600, 4096)), "endpoint-json")
					if partial {
						name := "inputs/endpoint.example.json"
						if d == "hl-ha-read" {
							name = "reader/endpoint.example.json"
						}
						need(inventory[k] == e.spec.Files[name].Hash, "initial-setting-drift")
					}
				}
			}
			legacy[k] = inventory[k]
			if f == "sources.json" || f == "ticket" || strings.HasSuffix(f, ".seed") {
				identity[k] = inventory[k]
			}
		}
		need(partial || len(expected) == 0, "missing-extension-file")
	}
	if observed == 0 {
		return "", 0
	}
	need(observed == 4 || partial, "missing-extension")
	if !partial {
		e.identity, e.legacy = hash(identity), hash(legacy)
		if retained == 0 {
			m := public(e.machine)
			need(bytes.Equal(append(encoded(m), '\n'), read(vol+"/hl-collector/sources.json", 0600, 8192)), "identity-drift")
			need(hex64.MatchString(trim(run("ha-ticket-digest", reader("hl-ha-read"), "ticket-digest"))), "ticket")
			if e.removing {
				return hash(inventory), retained
			}
			mode := trim(run("inputs-check", reader("hl-inputs"), "check"))
			e.wanted = enabled(mode, !absent(vol+"/hl-ha-read/ca.pem"))
			if slices.Contains(e.wanted, "ha") {
				need(trim(run("ha-check", reader("hl-ha-read"), "check")) == "OK", "invalid-ha")
			}
			if !absent(vol + "/hl-mihomo-read/endpoint.json") {
				need(trim(run("mihomo-check", reader("hl-mihomo-read"), "check")) == "OK", "invalid-mihomo")
			}
		}
	}
	return hash(inventory), retained
}
func enabled(inputs string, ha bool) []string {
	out := []string{"mihomo"}
	if inputs != "disabled" {
		need(slices.Contains([]string{"enabled 1", "enabled 2", "enabled 3", "enabled 4", "enabled 5"}, inputs), "unexpected-source")
		out = append(out, "inputs")
	}
	if ha {
		out = append(out, "ha")
	}
	return out
}
func (e *Engine) provision() {
	for _, d := range folders {
		p := join(vol, d)
		if absent(p) {
			mkdir(p)
		}
		folder(p, true)
		if helper, ok := helpers[d]; ok {
			if absent(join(p, d)) {
				create(join(p, d), e.file(helper), 0700)
			}
			need(checksum(join(p, d), 0700) == e.spec.Files[helper].Hash, "reader-binary")
		}
	}
	for _, n := range []string{"inputs", "reader"} {
		d := "hl-inputs"
		if n == "reader" {
			d = "hl-ha-read"
		}
		p := vol + "/" + d + "/endpoint.json"
		if absent(p) {
			create(p, e.file(n+"/endpoint.example.json"), 0600)
		}
	}
	for _, id := range roles {
		folder := "hl-inputs"
		if id == "ha" || id == "mihomo" {
			folder = "hl-" + id + "-read"
		}
		if absent(vol + "/" + folder + "/" + id + ".seed") {
			need(key(id, "init") == key(id, "public"), "created-identity")
		}
	}
	if absent(vol + "/hl-ha-read/ticket") {
		digest := trim(run("ticket-create", reader("hl-ha-read"), "ticket-init"))
		need(hex64.MatchString(digest) && digest == trim(run("ticket-check", reader("hl-ha-read"), "ticket-digest")), "ticket-generation")
	}
	file := vol + "/hl-collector/sources.json"
	if absent(file) {
		create(file, append(encoded(public(e.machine)), '\n'), 0600)
	}
	h, n := e.inspectExtensions(false)
	need(h != "" && n == 0 && slices.Equal(e.wanted, []string{"mihomo"}), "provisioned")
}
func (e *Engine) helper(toHold bool, p, d string) {
	source, ok := helpers[d]
	if !ok {
		return
	}
	spec := e.spec.Files[source]
	need(hex64.MatchString(spec.Hash) && spec.Mode == 0700, "missing-reader")
	target := join(p, d)
	folder(p, true)
	if toHold {
		if !absent(target) {
			removeKnown(target, spec.Hash, 0700)
		}
	} else {
		if absent(target) {
			create(target, e.file(source), 0700)
		}
		need(checksum(target, 0700) == spec.Hash, "reader-restore")
	}
}
func (e *Engine) relocate(toHold bool, expected string) {
	order := slices.Clone(folders)
	if toHold {
		slices.Reverse(order)
	}
	for _, n := range order {
		source, target := join(vol, n), join(suite, n)
		if !toHold {
			source, target = target, source
		}
		h, _ := e.inspectExtensions(false)
		need(h == expected && expected != "", "extension-preservation")
		if !absent(target) {
			need(absent(source), "both-locations")
			if toHold {
				e.helper(true, target, n)
			}
			continue
		}
		folder(source, true)
		if !toHold {
			e.helper(false, source, n)
		}
		renameFresh(source, target)
		syncDir(vol)
		syncDir(suite)
		if toHold {
			e.helper(true, target, n)
		}
	}
	h, n := e.inspectExtensions(false)
	need(h == expected && ((toHold && n == 4) || (!toHold && n == 0)), "relocation")
}
func checkInbox(publishers processes) {
	if absent(inbox) {
		return
	}
	folder(inbox, true)
	for _, n := range names(inbox) {
		id, ok := strings.CutSuffix(n, ".view")
		need(ok && slices.Contains(roles, id), "unexpected-input")
		role := id
		if slices.Contains(six, id) {
			role = "inputs"
		}
		need(publishers[role] > 1, "stale-input")
		metadata(join(inbox, n), 0600)
	}
}
