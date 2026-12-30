package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"homelab-agent/internal/auth"
	"homelab-agent/internal/observe"
)

func TestPrivateSite(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil || os.Chmod(root, 0700) != nil {
		t.Fatal("temporary root")
	}
	p := filepath.Join(root, "settings")
	out := filepath.Join(root, "cfg")
	v := input{Device: "/dev/disk/by-uuid/12345678-1234-4234-8234-123456789abc", Host: "home.example", Gateway: "192.0.2.1", LAN: "192.0.2.0/24", Clients: []string{"192.0.2.10"}, Retention: 7}
	b, _ := json.Marshal(v)
	secret := func() *strings.Reader { return strings.NewReader(strings.Repeat("x", 40) + "\n") }
	if os.WriteFile(p, b, 0600) != nil || os.Chmod(p, 0644) != nil {
		t.Fatal("setup")
	}
	if prepare(p, out, secret()) == nil {
		t.Fatal("shared input")
	}
	if os.Chmod(p, 0600) != nil || prepare(p, out, strings.NewReader("one\ntwo\n")) == nil {
		t.Fatal("password")
	}
	if err := prepare(p, out, secret()); err != nil {
		t.Fatal(err)
	}
	cfg, err := observe.Load(out)
	if err != nil || len(cfg.Sources) != 1 || cfg.Sources["wan"].Interval != 1 || cfg.Site.StorageMounts.PrimaryBlock != v.Device {
		t.Fatal("invalid profile")
	}
	raw, err := os.ReadFile(filepath.Join(out, "auth.json"))
	if err != nil || strings.Contains(string(raw), strings.Repeat("x", 40)) {
		t.Fatal("auth")
	}
	if _, err = auth.ParseConfigBytes(raw); err != nil {
		t.Fatal(err)
	}
	if prepare(p, out, secret()) == nil {
		t.Fatal("overwrite")
	}
	for _, file := range []string{"auth.json", "observe.json", "site.json"} {
		info, err := os.Lstat(filepath.Join(out, file))
		if err != nil || info.Mode() != 0600 {
			t.Fatal(file)
		}
	}
}
