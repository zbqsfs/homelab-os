// Package containerbridge implements the narrow HTTPS endpoint on a separate NAS.
// Its only writable objects are explicitly opted-in, non-critical test containers.
package containerbridge

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Config struct {
	Host       string   `json:"host"`
	Address    string   `json:"address"`
	Port       int      `json:"port"`
	Client     string   `json:"client"`
	Containers []string `json:"containers"`
}

var (
	idPattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	hostLabel    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	tokenPattern = regexp.MustCompile(`^[a-zA-Z0-9._~+/-]{32,128}=*$`)
	errInvalid   = errors.New("invalid bridge configuration or credential")
	errUnknown   = errors.New("container state unavailable")
)

func private(s string) bool {
	a, err := netip.ParseAddr(s)
	return err == nil && a.Is4() && (a.IsPrivate() || netip.MustParsePrefix("192.0.2.0/24").Contains(a))
}

func (c Config) ListenAddress() string {
	return net.JoinHostPort(c.Address, strconv.Itoa(c.Port))
}

// Driver is restricted to two operations. No routes expose arguments or commands.
type Driver interface {
	Inspect(ctx context.Context, id string) ([]byte, error)
	SetRunning(ctx context.Context, id string, running bool) error
}

type handler struct {
	host, client string
	token        [sha256.Size]byte
	driver       Driver
	allowed      map[string]bool
	mu           sync.Mutex
	pending      map[string]bool
}

// New uses the built-in Docker CLI driver unless supplied a test double.
func New(c Config, d Driver) (http.Handler, error) {
	if !private(c.Address) || !private(c.Client) || c.Address == c.Client || c.Port < 1024 || c.Port > 65535 || c.Port == 2375 || c.Port == 2376 || len(c.Host) > 253 || len(c.Containers) == 0 || len(c.Containers) > 32 {
		return nil, errInvalid
	}
	for _, part := range strings.Split(c.Host, ".") {
		if !hostLabel.MatchString(part) {
			return nil, errInvalid
		}
	}
	if ip, e := netip.ParseAddr(c.Host); e == nil && ip.String() != c.Address {
		return nil, errInvalid
	}
	token := os.Getenv("HL_MANAGED_NAS_TOKEN")
	if len(token) > 130 || !tokenPattern.MatchString(token) {
		return nil, errInvalid
	}
	if d == nil {
		d = docker{run: runDocker}
	}
	h := &handler{host: net.JoinHostPort(c.Host, strconv.Itoa(c.Port)), client: c.Client,
		token: sha256.Sum256([]byte("Bearer " + token)), driver: d, allowed: map[string]bool{}, pending: map[string]bool{}}
	for _, id := range c.Containers {
		if !idPattern.MatchString(id) || h.allowed[id] {
			return nil, errInvalid
		}
		h.allowed[id] = true
	}
	return h, nil
}

func (h *handler) authorized(r *http.Request) bool {
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || ip != h.client || r.TLS == nil || r.Host != h.host || len(r.Header.Values("Authorization")) != 1 {
		return false
	}
	for _, key := range []string{"Origin", "Forwarded", "X-Forwarded-For", "X-Real-IP"} {
		if len(r.Header.Values(key)) != 0 {
			return false
		}
	}
	got := sha256.Sum256([]byte(r.Header.Get("Authorization")))
	return subtle.ConstantTimeCompare(got[:], h.token[:]) == 1
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if !h.authorized(r) {
		w.WriteHeader(403)
		return
	}
	const base = "/v1/containers/"
	if !strings.HasPrefix(r.URL.Path, base) || r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.IsAbs() || r.ContentLength != 0 || len(r.TransferEncoding) > 0 {
		w.WriteHeader(400)
		return
	}
	id, op, hasOp := strings.Cut(strings.TrimPrefix(r.URL.Path, base), "/")
	read := r.Method == "GET" && !hasOp
	if !h.allowed[id] || (!read && (r.Method != "POST" || (op != "start" && op != "stop"))) {
		w.WriteHeader(404)
		return
	}
	if !read && len(r.Header.Values("If-Match")) != 1 {
		w.WriteHeader(428)
		return
	}
	if !h.mu.TryLock() {
		w.WriteHeader(503)
		return
	}
	defer h.mu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	state, tag, err := h.inspect(ctx, id)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	if read {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", tag)
		data, _ := json.Marshal(struct {
			ID          string `json:"id"`
			State       string `json:"state"`
			NonCritical bool   `json:"nonCritical"`
		}{id, state, true})
		w.Write(data)
		return
	}
	if h.pending[id] {
		w.WriteHeader(503)
		return
	}
	if r.Header.Get("If-Match") != tag || (op == "start") == (state == "running") {
		w.WriteHeader(412)
		return
	}
	// A timed-out CLI does not prove that the daemon cancelled the operation.
	// Do not accept a retry until the operator has reconciled and restarted us.
	h.pending[id] = true
	if h.driver.SetRunning(ctx, id, op == "start") != nil {
		w.WriteHeader(503)
		return
	}
	next, _, err := h.inspect(ctx, id)
	if err != nil || next == state || ctx.Err() != nil {
		w.WriteHeader(503)
		return
	}
	delete(h.pending, id)
	w.WriteHeader(204)
}

func (h *handler) inspect(ctx context.Context, id string) (string, string, error) {
	data, err := h.driver.Inspect(ctx, id)
	if err != nil || len(data) > 4096 || ctx.Err() != nil {
		return "", "", errUnknown
	}
	var v struct {
		ID, Label, Status, Started, Finished, RestartPolicy string
		RestartCount                                        *uint64
		Privileged, AutoRemove                              *bool
	}
	if json.Unmarshal(data, &v) != nil || v.ID != id || v.Label != "noncritical" || v.RestartCount == nil ||
		v.Privileged == nil || *v.Privileged || v.AutoRemove == nil || *v.AutoRemove || v.RestartPolicy != "no" {
		return "", "", errUnknown
	}
	if _, err := time.Parse(time.RFC3339Nano, v.Started); err != nil {
		return "", "", errUnknown
	}
	if _, err := time.Parse(time.RFC3339Nano, v.Finished); err != nil {
		return "", "", errUnknown
	}
	state := "running"
	if v.Status == "exited" {
		state = "stopped"
	} else if v.Status != "running" {
		return "", "", errUnknown
	}
	hash := sha256.Sum256(data)
	return state, `"` + hex.EncodeToString(hash[:]) + `"`, nil
}
