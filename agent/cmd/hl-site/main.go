// Command hl-site initializes a new private profile. It never probes the network,
// writes the mount or replaces an existing installation.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"homelab-agent/internal/auth"
	"homelab-agent/internal/observe"
)

type input struct {
	Device       string            `json:"device"`
	Host         string            `json:"host"`
	Gateway      string            `json:"gateway"`
	LAN          string            `json:"lan"`
	Clients      []string          `json:"clients"`
	Retention    int               `json:"retentionDays"`
	Links        map[string]string `json:"links,omitempty"`
	Protected    []string          `json:"protected,omitempty"`
	ServiceHosts []string          `json:"serviceHosts,omitempty"`
}

var bad = errors.New("invalid local settings or insecure path")
var devicePattern = regexp.MustCompile("^/dev/disk/by-uuid/[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$")

func privateParent(p string) bool {
	d := filepath.Dir(p)
	physical, err := filepath.EvalSymlinks(d)
	if !filepath.IsAbs(p) || filepath.Clean(p) != p || err != nil || physical != d {
		return false
	}
	fi, err := os.Stat(d)
	return err == nil && fi.Mode() == os.ModeDir|0700 && fi.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

func settings(path string) (input, error) {
	var p input
	if !privateParent(path) {
		return p, bad
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return p, bad
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.Mode() != 0600 || fi.Sys().(*syscall.Stat_t).Nlink != 1 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return p, bad
	}
	data, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil || len(data) > 65536 {
		return p, bad
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&p) != nil || dec.Decode(new(any)) != io.EOF || !devicePattern.MatchString(p.Device) {
		return p, bad
	}
	return p, nil
}

func prepare(path, out string, secret io.Reader) error {
	p, err := settings(path)
	if err != nil || !privateParent(out) {
		return bad
	}
	site := map[string]any{
		"gatewayIp": p.Gateway, "lanSubnet": p.LAN, "allowedHosts": []string{p.Host},
		"storageMounts": map[string]string{"primaryMount": "/mnt/hl-data", "primaryBlockDev": p.Device, "routerDataDir": "/mnt/hl-data/apps/hl-home"},
	}
	profile := observe.Profile{Version: 1, Mode: "observe", Clients: p.Clients, RetentionDays: p.Retention, Protected: p.Protected, Links: p.Links, ServiceHosts: p.ServiceHosts,
		Sources: map[string]observe.Source{"wan": {Interval: 1, TTL: 4, Timeout: 2}}}
	password, err := io.ReadAll(io.LimitReader(secret, 4097))
	if err != nil || len(password) > 4096 {
		return bad
	}
	password = bytes.TrimSuffix(bytes.TrimSuffix(password, []byte("\n")), []byte("\r"))
	if len(password) < 12 || strings.TrimSpace(string(password)) == "" || bytes.ContainsAny(password, "\r\n\x00") {
		return errors.New("one nonempty password line of at least 12 bytes required")
	}
	config, err := auth.BuildConfig(string(password), nil)
	if err != nil {
		return bad
	}
	// Create exclusively. An invalid profile leaves only non-secret inputs for inspection.
	if os.Mkdir(out, 0700) != nil {
		return errors.New("new private destination required")
	}
	write := func(name string, v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return bad
		}
		f, err := os.OpenFile(filepath.Join(out, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return bad
		}
		if _, err = f.Write(append(b, '\n')); err == nil {
			err = f.Sync()
		}
		if e := f.Close(); err != nil || e != nil {
			return bad
		}
		return nil
	}
	if write("site.json", site) != nil || write("observe.json", profile) != nil {
		return bad
	}
	if _, err := observe.Load(out); err != nil {
		return errors.New("site or profile rejected")
	}
	return write("auth.json", config)
}

func main() {
	path := flag.String("input", "", "absolute path to private settings")
	out := flag.String("out", "", "new private configuration directory")
	flag.Parse()
	st, err := os.Stdin.Stat()
	if flag.NArg() != 0 || *path == "" || *out == "" || err != nil || st.Mode()&os.ModeCharDevice != 0 {
		fmt.Fprintln(os.Stderr, "usage: hl-site -input SETTINGS -out NEW_DIRECTORY < password-file")
		os.Exit(2)
	}
	syscall.Umask(0077)
	if err := prepare(*path, *out, os.Stdin); err != nil {
		fmt.Fprintln(os.Stderr, "BLOCK", err)
		os.Exit(1)
	}
	fmt.Println("OK private observe profile initialized")
}
