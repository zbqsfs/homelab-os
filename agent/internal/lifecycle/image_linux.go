package lifecycle

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"homelab-agent/internal/auth"
)

// These paths describe one supported image layout. An override must replace
// every consumer together (including the startup script and deployment checks).
const (
	volume      = "mnt/hl-data"
	app         = volume + "/apps/hl-home"
	ledger      = volume + "/.homelab-lifecycle"
	binary      = app + "/homelab-observe"
	history     = app + "/history.db"
	initFile    = "etc/init.d/homelab-observe"
	keepFile    = "lib/upgrade/keep.d/homelab-observe"
	startLink   = "etc/rc.d/S95homelab-observe"
	stopLink    = "etc/rc.d/K10homelab-observe"
	target      = "../init.d/homelab-observe"
	maxImage    = 128 << 20
	maxMetadata = 2 << 20
	minSpace    = 256 << 20
)

const initTemplate = `#!/bin/sh /etc/rc.common
# Dedicated observer. No shell environment files or network dependencies.
START=95
STOP=10
USE_PROCD=1
start_service() {
  local app=/mnt/hl-data/apps/hl-home
  local bin="$app/homelab-observe"
  awk '$5=="/mnt/hl-data" {mounted=1} END {exit !mounted}' /proc/self/mountinfo || return 1
  [ -x "$bin" ] && [ -d "$app/dist" ] || return 1
  [ ! -f /mnt/hl-data/.homelab-lifecycle/pending.json ] || return 1
  [ "$(sha256sum "$bin" | awk '{print $1}')" = "@OBSERVER_SHA256@" ] || return 1
  procd_open_instance
  procd_set_param command "$bin" -listen 127.0.0.1:4180 -data "$app" -static "$app/dist"
  procd_set_param env GOMAXPROCS=2 GOMEMLIMIT=160MiB TZ=CST-8
  procd_set_param stdout 1
  procd_set_param stderr 1
  procd_close_instance
}
`

var (
	privateFiles = []string{app + "/site.json", app + "/observe.json", app + "/auth.json"}
	serviceFiles = []string{initFile, keepFile, startLink, stopLink}
	webPath      = regexp.MustCompile(`^dist/(assets/)?[A-Za-z0-9_][A-Za-z0-9._-]*\.(css|js|png|svg|html|ico|woff2|json|webmanifest)$`)
	digestRE     = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type entry struct {
	SHA256 string      `json:"sha256"`
	Mode   fs.FileMode `json:"mode"`
	UID    uint32      `json:"uid"`
	GID    uint32      `json:"gid"`
	Size   int64       `json:"size"`
	Link   string      `json:"link,omitempty"`
}

type state struct {
	Manual         bool             `json:"manual,omitempty"`
	AuthBase       string           `json:"authBase,omitempty"`
	SessionVersion int              `json:"sessionVersion,omitempty"`
	Revision       string           `json:"revision"`
	Phase          string           `json:"phase"`
	Release        string           `json:"release,omitempty"`
	Files          map[string]entry `json:"files"`
	Rollback       string           `json:"rollback,omitempty"`
}

func sum(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func digestOf(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return sum(b)
}

func dataEntry(b []byte, mode fs.FileMode) entry {
	return entry{sum(b), mode, uint32(os.Geteuid()), uint32(os.Getegid()), int64(len(b)), ""}
}

func allowed(name string) bool {
	return slices.Contains(serviceFiles, name) || slices.Contains(privateFiles, name) || name == binary || name == history ||
		(strings.HasPrefix(name, app+"/") && webPath.MatchString(strings.TrimPrefix(name, app+"/")))
}

func (s state) validate() error {
	switch s.Phase {
	case "clean", "installed", "disabled", "retained":
	default:
		return errors.New("unknown ledger state")
	}
	if len(s.Files) > 1024 || (s.Phase == "clean" && len(s.Files) != 0) ||
		(s.Phase != "clean" && !digestRE.MatchString(s.Release)) || s.Files == nil {
		return errors.New("invalid ledger files or release")
	}
	for name, e := range s.Files {
		if (s.Manual && slices.Contains(serviceFiles, name)) || !allowed(name) || !digestRE.MatchString(e.SHA256) || e.Mode&^0777 != 0 || e.Size < 0 || e.Size > maxImage {
			return errors.New("invalid ownership record")
		}
		if name == startLink || name == stopLink {
			if e.Link != target || e.SHA256 != sum([]byte(target)) {
				return errors.New("invalid boot link")
			}
		} else if e.Link != "" {
			return errors.New("unexpected link in ledger")
		}
	}
	if s.Phase != "clean" {
		if !digestRE.MatchString(s.AuthBase) || s.SessionVersion < 0 {
			return errors.New("invalid authentication stamp")
		}
		for _, p := range privateFiles {
			if s.Files[p].Mode != 0600 {
				return errors.New("missing private file")
			}
		}
	}
	for _, p := range []string{binary, app + "/dist/index.html", keepFile, initFile, startLink, stopLink} {
		required := s.Phase == "installed" || s.Phase == "disabled" && p != startLink && p != stopLink
		if s.Manual && slices.Contains(serviceFiles, p) {
			required = false
		}
		if _, ok := s.Files[p]; ok != required {
			return errors.New("inconsistent image state")
		}
	}
	return nil
}

func checkPath(r tree, path string) error {
	for dir := filepath.Dir(path); dir != "."; dir = filepath.Dir(dir) {
		st, err := r.Lstat(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !st.IsDir() {
			return fmt.Errorf("unsafe directory %s", dir)
		}
		if _, ok := r.(volumeTree); ok && dir == volume {
			break
		}
	}
	return nil
}

func inspect(r tree, path string, limit int64) (entry, []byte, error) {
	if err := checkPath(r, path); err != nil {
		return entry{}, nil, err
	}
	info, err := r.Lstat(path)
	if err != nil {
		return entry{}, nil, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	if stat.Nlink != 1 || info.Size() > limit || info.Mode()&(os.ModeSetgid|os.ModeSetuid|os.ModeSticky) != 0 {
		return entry{}, nil, fmt.Errorf("unsafe file %s", path)
	}
	e := entry{Mode: info.Mode().Perm(), UID: stat.Uid, GID: stat.Gid, Size: info.Size()}
	var b []byte
	switch {
	case (path == startLink || path == stopLink) && info.Mode()&fs.ModeSymlink != 0:
		e.Link, err = r.Readlink(path)
		b = []byte(e.Link)
	case info.Mode().IsRegular():
		f, openErr := r.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if openErr != nil {
			return entry{}, nil, openErr
		}
		defer f.Close()
		actual, statErr := f.Stat()
		if statErr != nil || !os.SameFile(info, actual) {
			return entry{}, nil, errors.New("file changed during open")
		}
		b, err = io.ReadAll(io.LimitReader(f, limit+1))
	default:
		return entry{}, nil, fmt.Errorf("unexpected file type %s", path)
	}
	if err != nil || int64(len(b)) != e.Size {
		return entry{}, nil, fmt.Errorf("short or concurrent read %s", path)
	}
	e.SHA256 = sum(b)
	return e, b, nil
}

// A deterministic manifest binds relative paths to content; its expected digest
// must be distributed independently, never inferred from the target bundle.
func Digest(dir string) (string, error) {
	hash, _, err := loadBundle(dir)
	return hash, err
}
func loadBundle(dir string) (string, map[string][]byte, error) {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return "", nil, err
	}
	defer r.Close()
	files := map[string][]byte{}
	sums := map[string]string{}
	var size int64
	err = fs.WalkDir(r.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (path == "." || path == "dist" || path == "dist/assets") {
			return nil
		}
		if len(files) >= 1000 || path != "homelab-observe" && !webPath.MatchString(path) ||
			slices.Contains([]string{"site.json", "observe.json", "auth.json", "api-tokens.json"}, filepath.Base(path)) {
			return errors.New("unexpected bundle path")
		}
		e, b, err := inspect(r, path, maxImage-size)
		if err != nil {
			return err
		}
		size += e.Size
		if e.Size == 0 {
			return errors.New("empty bundle file")
		}
		files[app+"/"+path] = b
		sums[path] = e.SHA256
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	if files[app+"/dist/index.html"] == nil {
		return "", nil, errors.New("missing dist/index.html")
	}
	info, err := buildinfo.Read(bytes.NewReader(files[binary]))
	if err != nil || info.Path != "homelab-agent/cmd/homelab-observe" {
		return "", nil, errors.New("expected observer Go binary")
	}
	settings := map[string]string{}
	for _, s := range info.Settings {
		settings[s.Key] = s.Value
	}
	if settings["GOOS"] != "linux" || settings["GOARCH"] != "amd64" {
		return "", nil, errors.New("expected linux/amd64")
	}
	return digestOf(sums), files, nil
}

func configFiles(r tree, dir, device string) (map[string][]byte, error) {
	values := map[string][]byte{}
	for _, name := range privateFiles {
		e, b, err := inspect(r, filepath.Join(dir, filepath.Base(name)), maxMetadata)
		if err != nil || e.Mode != 0600 || e.UID != uint32(os.Geteuid()) {
			return nil, fmt.Errorf("%s unavailable or not private", filepath.Base(name))
		}
		values[name] = b
	}
	var site struct {
		StorageMounts struct{ PrimaryMount, RouterDataDir, PrimaryBlockDev string }
	}
	var observe struct {
		Version int
		Mode    string
		Clients []string
	}
	var a auth.Config
	authRaw := values[app+"/auth.json"]
	_, authErr := auth.ParseConfigBytes(authRaw)
	if json.Unmarshal(values[app+"/site.json"], &site) != nil ||
		site.StorageMounts.PrimaryMount != "/"+volume || site.StorageMounts.RouterDataDir != "/"+app ||
		site.StorageMounts.PrimaryBlockDev != device ||
		json.Unmarshal(values[app+"/observe.json"], &observe) != nil || observe.Version != 1 || observe.Mode != "observe" || len(observe.Clients) == 0 ||
		authErr != nil || json.Unmarshal(authRaw, &a) != nil || !a.Enabled || a.ProxySecretHex == "" ||
		len(a.WhitelistMACs)+len(a.WhitelistTailscaleIPs) != 0 {
		return nil, errors.New("private configuration does not match observer layout, profile, device or authentication")
	}
	return values, nil
}

// Logout rotates only sessionVersion. This is an application-owned write,
// not permission to accept new keys, an older session epoch or extra fields.
func authStamp(b []byte) (string, int, error) {
	var v auth.Config
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&v) != nil || v.SessionVersion < 0 || d.Decode(new(any)) != io.EOF {
		return "", 0, errors.New("unexpected auth schema")
	}
	n := v.SessionVersion
	v.SessionVersion = 0
	return digestOf(v), n, nil
}

func syncLogout(r tree, s *state) error {
	if s.Phase == "clean" {
		return nil
	}
	const path = app + "/auth.json"
	expected := s.Files[path]
	got, b, err := inspect(r, path, maxMetadata)
	if err != nil {
		return err
	}
	if expected == got {
		return nil
	}
	stamp, n, err := authStamp(b)
	if err != nil || stamp != s.AuthBase || n <= s.SessionVersion || expected.Mode != got.Mode || got.UID != expected.UID || got.GID != expected.GID {
		return errors.New("authentication drift; review separately")
	}
	s.Files[path] = got
	s.SessionVersion = n
	return nil
}
