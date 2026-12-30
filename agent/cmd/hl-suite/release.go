package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// Kit is the hash of the exact bytes supplied by the release builder. A
// predecessor is accepted only when it is explicitly pinned by the new kit.
func readSpec(raw string) Spec {
	need(len(raw) > 0 && len(raw) <= 8<<20, "missing-release-manifest")
	var spec Spec
	decoded([]byte(raw), &spec)
	need(!spec.Fixture, "fixture-release")
	validateRelease(spec.New, spec.Files, spec.Archive)
	if p := spec.Previous; p != nil {
		need(hex64.MatchString(p.Kit) && p.Kit != sum([]byte(raw)), "invalid-predecessor")
		validateRelease(p.New, p.Files, p.Archive)
		// The paired core checks its own init template during unregistration.
		need(p.New.Template == spec.New.Template, "incompatible-init-template")
		spec.Old = p.New
	}
	return spec
}
func validateRelease(r Release, files map[string]File, archive string) {
	need(hex64.MatchString(archive) && hash(r.Assets) == r.ID && len(r.Assets) > 1 && hex64.MatchString(r.Assets["homelab-observe"]) && hex64.MatchString(r.Assets["dist/index.html"]), "invalid-bundle")
	expected := map[string]os.FileMode{"gateway/homelab": 0700, "gateway/hlctl": 0700, "startup/homelab-collect": 0700, "reader/endpoint.example.json": 0600, "inputs/endpoint.example.json": 0600}
	for _, path := range helpers {
		expected[path] = 0700
	}
	for name, mode := range expected {
		need(files[name].Mode == mode, "missing-package-file")
	}
	for path, f := range files {
		need(filepath.IsLocal(path) && filepath.Clean(path) == path && safePath.MatchString("/"+path) && hex64.MatchString(f.Hash) && (f.Mode == 0600 || f.Mode == 0700), "invalid-package-file")
		need(expected[path] != 0 || strings.HasPrefix(path, "gateway/"), "unexpected-package-file")
		if name, ok := strings.CutPrefix(path, "gateway/bundle/"); ok {
			need(r.Assets[name] == f.Hash, "unexpected-bundle-member")
		}
	}
	for name, digest := range r.Assets {
		mode := os.FileMode(0600)
		if name == "homelab-observe" {
			mode = 0700
		} else {
			need(strings.HasPrefix(name, "dist/"), "unsupported-asset")
		}
		need(files["gateway/bundle/"+name] == (File{digest, mode}), "missing-bundle-member")
	}
	need(strings.Count(r.Template, "@OBSERVER_SHA256@") == 1 && strings.Count(r.Template, "@OBSERVER_UUID@") == 1 && files["gateway/examples/homelab-observe.init.example"].Hash == sum([]byte(r.Template)), "init-template")
}

func (e *Engine) prior(kit string) bool {
	return e.spec.Previous != nil && kit == e.spec.Previous.Kit
}
func (e *Engine) readOwner(data []byte) Receipt {
	var r Receipt
	decoded(data, &r)
	need(bytes.Equal(data, encoded(r)) && r.Device == e.args.Device && r.Machine == e.machine && hex64.MatchString(r.Extensions), "suite-identity")
	need((r.Kit == e.kit && r.Version == 2) || (e.prior(r.Kit) && (r.Version == 2 || r.Version == 0)), "untrusted-owner")
	return r
}
func (e *Engine) matchOwner(owned Receipt) {
	if owned.Version == 0 {
		// Older receipts also pin the exact defaults and all three executables.
		need(e.prior(owned.Kit) && owned.Extensions == e.legacy, "old-receipt-drift")
	} else {
		need(owned.Extensions == e.identity && e.identity != "", "extension-identity-changed")
	}
}
func (e *Engine) allowedCode(name, digest string) bool {
	if e.old && e.spec.Previous != nil && e.spec.Previous.Files[name].Hash == digest {
		return true
	}
	return (!e.old || e.upgrading) && e.spec.Files[name].Hash == digest
}
func (e *Engine) validateConfig(dir string) {
	folder(dir, true)
	exact(dir, []string{"auth.json", "site.json", "observe.json"})
	checkSite(read(join(dir, "site.json"), 0600, 2<<20), read(join(dir, "observe.json"), 0600, 2<<20), e.args.Device)
}
func checkSite(site, observe []byte, device string) {
	var layout struct {
		StorageMounts struct{ PrimaryMount, RouterDataDir, PrimaryBlockDev string }
	}
	var profile struct {
		Mode    string
		Version int
		Sources map[string]json.RawMessage
	}
	decoded(site, &layout)
	decoded(observe, &profile)
	m := layout.StorageMounts
	need(m.PrimaryMount == vol && m.RouterDataDir == app && m.PrimaryBlockDev == device, "profile-device")
	need(profile.Version == 1 && profile.Mode == "observe", "profile-mode")
	for name := range profile.Sources {
		need(name == "wan", "conflicting-profile-source")
	}
}

// Replace only a matched suite artifact after the caller has acquired the
// volume lock. No secret, configuration or history path is ever passed here.
func replaceKnown(path, previous string, data []byte, mode os.FileMode) {
	dir := filepath.Dir(path)
	folder(dir, true)
	need(checksum(path, mode) == previous, "stale-artifact")
	f, err := os.CreateTemp(dir, ".hl-suite-write-")
	need(err == nil, "artifact-temporary")
	defer f.Close()
	_, err = f.Write(data)
	need(err == nil && f.Chmod(mode) == nil && f.Sync() == nil && f.Close() == nil, "artifact-write")
	need(checksum(f.Name(), mode) == sum(data) && checksum(path, mode) == previous, "artifact-drift")
	need(os.Rename(f.Name(), path) == nil, "artifact-replace")
	syncDir(dir)
	need(checksum(path, mode) == sum(data), "artifact-result")
}
func (e *Engine) updateHelpers() {
	for _, d := range folders {
		name, ok := helpers[d]
		if !ok {
			continue
		}
		path := reader(d)
		h := checksum(path, 0700)
		need(e.allowedCode(name, h), "untrusted-reader")
		if h != e.spec.Files[name].Hash {
			replaceKnown(path, h, e.file(name), 0700)
		}
	}
}

// The core writes the exact same serialized state into both files. Verify
// their association before stopping anything, even on a running installation.
func checkCommit(state, record []byte) {
	var tx struct {
		Operation string
		After     json.RawMessage
	}
	decoded(record, &tx)
	need(strings.HasPrefix(tx.Operation, "trial-") && bytes.Equal(tx.After, state), "ledger-transaction-drift")
}
