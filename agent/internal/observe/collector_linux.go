package observe

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"
	"homelab-agent/internal/projection"
)

// External to the installation. Only an explicit, machine-bound opt-in
// enables this extension. No scripts, network destinations or secrets.
type collectorConfig struct {
	Version int               `json:"version"`
	Machine string            `json:"machine"`
	Devices bool              `json:"devices"`
	Keys    map[string]string `json:"keys"`
}

var projectionTTL = map[string]int{"mihomo": 8, "ips": 150, "nav": 300, "status": 180, "ac": 150, "pve": 180, "nas": 300, "ha": 150}

const feedDir = "hl-collector"

func protectedInput(base, name string, limit int64, ram bool) ([]byte, error) {
	b, e := unix.Open(base, unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_RDONLY, 0)
	if e != nil {
		return nil, invalid
	}
	defer unix.Close(b)
	var fs unix.Statfs_t
	if ram && (unix.Fstatfs(b, &fs) != nil || fs.Type != unix.TMPFS_MAGIC) {
		return nil, invalid
	}
	open := func(fd int, path string, extra uint64) (int, error) {
		return unix.Openat2(fd, path, &unix.OpenHow{Flags: unix.O_CLOEXEC | unix.O_NONBLOCK | unix.O_NOFOLLOW | unix.O_RDONLY | extra, Resolve: unix.RESOLVE_NO_XDEV | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_BENEATH})
	}
	dir, e := open(b, feedDir, unix.O_DIRECTORY)
	if e != nil {
		return nil, e
	}
	defer unix.Close(dir)
	var st unix.Stat_t
	if unix.Fstat(dir, &st) != nil || st.Uid != 0 || st.Gid != 0 || st.Mode != unix.S_IFDIR|0700 {
		return nil, invalid
	}
	fd, e := open(dir, name, 0)
	if ram && errors.Is(e, unix.ENOENT) {
		return nil, errNoPublication
	}
	if e != nil {
		return nil, invalid
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	if unix.Fstat(fd, &st) != nil || st.Uid != 0 || st.Gid != 0 || st.Mode != unix.S_IFREG|0600 || st.Nlink != 1 || st.Size <= 0 || st.Size > limit {
		return nil, invalid
	}
	data, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil || int64(len(data)) != st.Size {
		return nil, invalid
	}
	return data, nil
}

func parseCollector(raw []byte, machine string, sources map[string]Source) (map[string]ed25519.PublicKey, error) {
	var cfg collectorConfig
	if strict(raw, &cfg) != nil || cfg.Version != 1 || machine != cfg.Machine || len(machine) != 64 || (!cfg.Devices && len(cfg.Keys) == 0) {
		return nil, invalid
	}
	if cfg.Devices {
		if _, exists := sources["devices"]; exists {
			return nil, invalid
		}
		sources["devices"] = Source{Interval: 30, TTL: 45, Timeout: 3}
	}
	keys := map[string]ed25519.PublicKey{}
	used := map[string]bool{}
	for id, value := range cfg.Keys {
		ttl := projectionTTL[id]
		pk, e := hex.DecodeString(value)
		_, exists := sources[id]
		if ttl == 0 || exists || e != nil || len(pk) != ed25519.PublicKeySize || value != hex.EncodeToString(pk) || used[value] || value == strings.Repeat("0", 64) {
			return nil, invalid
		}
		used[value] = true
		keys[id] = ed25519.PublicKey(pk)
		if id == "mihomo" {
			for _, part := range controllerParts {
				if _, present := sources[part]; present {
					return nil, invalid
				}
				sources[part] = Source{localView: true, Interval: 2, TTL: ttl, Timeout: 2}
			}
			continue
		}
		sources[id] = Source{localView: true, Interval: 3, TTL: ttl, Timeout: 2}
	}
	return keys, nil
}

func checkPublication(id string, pk ed25519.PublicKey, b []byte, now time.Time) (json.RawMessage, error) {
	if len(b) <= ed25519.SignatureSize || len(b) > maxBody+ed25519.SignatureSize || len(pk) != ed25519.PublicKeySize || projectionTTL[id] == 0 {
		return nil, invalid
	}
	body := b[ed25519.SignatureSize:]
	if !ed25519.Verify(pk, append([]byte("homelab-projection-v1\x00"+id+"\x00"), body...), b[:ed25519.SignatureSize]) {
		return nil, invalid
	}
	at, ok := projection.SampleTime(id, body)
	if !ok || at.After(now) || now.Sub(at) >= time.Duration(projectionTTL[id])*time.Second {
		return nil, projection.ErrStale
	}
	return body, nil
}

func (p *Profile) withCollector(fetch readFunc) (*Profile, readFunc, error) {
	const base = "/mnt/hl-data"
	readConfig := func() ([]byte, error) { return protectedInput(base, "sources.json", 8192, false) }
	// No side effects on an unmodified installation, even on a kernel too
	// old for openat2. Present but invalid opt-ins always fail closed.
	if _, e := os.Lstat(base + "/" + feedDir); os.IsNotExist(e) {
		return p, fetch, nil
	}
	raw, e := readConfig()
	if e != nil {
		return nil, nil, errors.New("untrusted collector manifest")
	}
	uuid, e := os.ReadFile("/sys/class/dmi/id/product_uuid")
	if e != nil || len(strings.TrimSpace(string(uuid))) != 36 {
		return nil, nil, invalid
	}
	machine := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(string(uuid)))))
	q := *p
	q.Sources = maps.Clone(p.Sources)
	if q.Sources == nil {
		q.Sources = map[string]Source{}
	}
	keys, e := parseCollector(raw, hex.EncodeToString(machine[:]), q.Sources)
	if e != nil {
		return nil, nil, errors.New("invalid collector scope or identity")
	}
	sum := sha256.Sum256(raw)
	q.manifestOK = func() bool { r, e := readConfig(); return e == nil && sha256.Sum256(r) == sum }
	return &q, func(ctx context.Context, id string, s Source) (json.RawMessage, error) {
		if !s.localView {
			return fetch(ctx, id, s)
		}
		if id == "version" {
			id = "mihomo"
		}
		pk, ok := keys[id]
		if !ok || ctx.Err() != nil {
			return nil, invalid
		}
		body, e := protectedInput("/tmp", id+".view", maxBody+ed25519.SignatureSize, true)
		if errors.Is(e, unix.ENOENT) || errors.Is(e, errNoPublication) {
			return nil, errNoPublication
		}
		if e != nil {
			return nil, invalid
		}
		return checkPublication(id, pk, body, time.Now())
	}, nil
}
