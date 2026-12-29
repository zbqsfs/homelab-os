package observe

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"homelab-agent/internal/auth"
	"homelab-agent/internal/httpx"
)

// Probes are an independent opt-in mode. They never inherit legacy speed
// hosts, proxy credentials, controller settings, or ambient proxy variables.
type Probes struct {
	AdminClients []string      `json:"adminClients"`
	LAN          bool          `json:"lan,omitempty"`
	WANEgress    string        `json:"wanEgress,omitempty"`
	Targets      []ProbeTarget `json:"targets,omitempty"`
}

type ProbeTarget struct {
	ID      string      `json:"id"`
	Host    string      `json:"host"`
	Address string      `json:"address"`
	Proxy   *BoundProxy `json:"proxy,omitempty"`
}

type BoundProxy struct {
	Port   int    `json:"port"`
	Egress string `json:"egress"`
}

func publicV4(s string) bool {
	a, err := netip.ParseAddr(s)
	if err != nil || !a.Is4() || a.String() != s || !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	// Reject special-use, carrier NAT, documentation and benchmarking networks.
	for _, n := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4"} {
		if netip.MustParsePrefix(n).Contains(a) {
			return false
		}
	}
	return true
}

var probeLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func (p *Profile) validProbes() bool {
	c := p.Probes
	if p.Mode == "observe" {
		return c == nil
	}
	if p.Mode != "probe" || c == nil || len(c.AdminClients) == 0 || (!c.LAN && len(c.Targets) == 0) || len(c.Targets) > 8 {
		return false
	}
	for i, ip := range c.AdminClients {
		if !slices.Contains(p.Clients, ip) || slices.Contains(c.AdminClients[:i], ip) {
			return false
		}
	}
	if len(c.Targets) == 0 {
		return c.WANEgress == ""
	}
	if !publicV4(c.WANEgress) {
		return false
	}
	ids := map[string]bool{"lan": true}
	ports := map[int]bool{}
	for _, t := range c.Targets {
		if !regexpID.MatchString(t.ID) || ids[t.ID] || len(t.Host) > 253 || !strings.Contains(t.Host, ".") || !publicV4(t.Address) {
			return false
		}
		if _, err := netip.ParseAddr(t.Host); err == nil {
			return false
		}
		for _, part := range strings.Split(t.Host, ".") {
			if !probeLabel.MatchString(part) {
				return false
			}
		}
		if b := t.Proxy; b != nil {
			if b.Port < 10240 || b.Port > 65535 || ports[b.Port] || !publicV4(b.Egress) || b.Egress == c.WANEgress {
				return false
			}
			ports[b.Port] = true
		}
		ids[t.ID] = true
	}
	return true
}

const (
	probePath     = api + "/probe"
	probeBytes    = 1 << 20
	probeTimeout  = 20 * time.Second
	probeInterval = 30 * time.Second
	probeHeader   = "X-HL-Probe"
)

type probeChoice struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Server string `json:"server"`
	target ProbeTarget
}

func (s *server) probeChoices(r *http.Request) []probeChoice {
	p := s.e.profile
	c := p.Probes
	choices := []probeChoice{}
	if p.Mode != "probe" || c == nil || !slices.Contains(c.AdminClients, r.Header.Get("X-Forwarded-For")) || !p.unchanged() {
		return choices
	}
	if c.LAN {
		choices = append(choices, probeChoice{ID: "lan", Kind: "lan", Server: r.Host})
	}
	for _, t := range c.Targets {
		kind := "wan"
		if t.Proxy != nil {
			kind = "proxy"
		}
		choices = append(choices, probeChoice{t.ID, kind, t.Host, t})
	}
	return choices
}

// Exactly one in-memory job. A disconnected client cannot leave a worker
// behind. Only the latest result is retained, scoped to cookie + job id.
type probeManager struct {
	mu      sync.Mutex
	job     *probeJob
	next    time.Time
	network probeNetwork
}
type probeJob struct {
	ctx    context.Context
	cancel context.CancelFunc
	owner  [32]byte
	choice probeChoice
	busy   bool
	result probeResult
}
type probeResult struct {
	ID           string  `json:"id"`
	State        string  `json:"state"`
	Started      int64   `json:"started"`
	Upload       int64   `json:"upload"`
	Download     int64   `json:"download"`
	UploadMbps   float64 `json:"uploadMbps,omitempty"`
	DownloadMbps float64 `json:"downloadMbps,omitempty"`
	Verified     bool    `json:"verified"`
}

func (m *probeManager) stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j := m.job; j != nil {
		j.cancel()
	}
}

func (s *server) probe(w http.ResponseWriter, r *http.Request) {
	choices := s.probeChoices(r)
	route := r.Method + " " + strings.TrimPrefix(r.URL.Path, probePath)
	if r.Method == "GET" && r.URL.Path == probePath {
		httpx.WriteJSONStatus(w, 200, map[string]any{"targets": choices, "bytes": probeBytes, "timeoutSec": int(probeTimeout.Seconds()), "intervalSec": int(probeInterval.Seconds())})
		return
	}
	cookie, err := r.Cookie(auth.SessionCookieName)
	if err != nil || len(choices) == 0 {
		reject(w, 403)
		return
	}
	owner := sha256.Sum256([]byte(cookie.Value + "|" + r.Header.Get("X-Forwarded-For") + "|" + r.Host))
	m := &s.probes
	if route == "POST /start" {
		var req struct {
			ID      string `json:"id"`
			Confirm bool   `json:"confirm"`
		}
		if !decode(r, &req) || !req.Confirm {
			reject(w, 400)
			return
		}
		for _, c := range choices {
			if c.ID != req.ID {
				continue
			}
			m.mu.Lock()
			now := time.Now()
			if now.Before(m.next) || m.job != nil && m.job.busy {
				m.mu.Unlock()
				reject(w, 429)
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
			result := probeResult{ID: rand.Text(), Started: now.UnixMilli(), State: "ready"}
			m.job = &probeJob{ctx: ctx, cancel: cancel, owner: owner, choice: c, result: result}
			m.next = now.Add(probeInterval)
			m.mu.Unlock()
			httpx.WriteJSONStatus(w, 200, result)
			return
		}
		reject(w, 403)
		return
	}

	if route == "POST /run" || route == "POST /cancel" {
		var empty struct{}
		if !decode(r, &empty) {
			reject(w, 400)
			return
		}
	}
	m.mu.Lock()
	j := m.job
	if j == nil || j.owner != owner || len(r.Header.Values(probeHeader)) != 1 || j.result.ID != r.Header.Get(probeHeader) || time.Since(time.UnixMilli(j.result.Started)) > time.Minute {
		m.mu.Unlock()
		reject(w, 403)
		return
	}
	if route == "POST /cancel" {
		j.cancel()
	}
	if j.ctx.Err() != nil && !j.busy && (j.result.State == "ready" || j.result.State == "uploaded") {
		j.result.State = probeOutcome(j.ctx.Err())
	}
	if route == "GET /status" || route == "POST /cancel" {
		result := j.result
		m.mu.Unlock()
		httpx.WriteJSONStatus(w, 200, result)
		return
	}
	lan := j.choice.Kind == "lan"
	allowed := j.result.State == "ready" && ((lan && route == "POST /upload") || (!lan && route == "POST /run")) ||
		j.result.State == "uploaded" && lan && route == "GET /download"
	if !allowed || j.busy || j.ctx.Err() != nil {
		m.mu.Unlock()
		reject(w, 409)
		return
	}
	if route == "POST /upload" && (r.ContentLength != probeBytes || len(r.TransferEncoding) > 0 || r.Header.Get("Content-Encoding") != "") {
		m.mu.Unlock()
		reject(w, 413)
		return
	}
	j.busy = true
	result := j.result
	j.result.State = "running"
	m.mu.Unlock()

	// Remote execution is synchronous and inherits both disconnect and explicit
	// cancellation. The LAN copy also interrupts blocked socket reads/writes.
	stop := context.AfterFunc(r.Context(), j.cancel)
	if !lan {
		result.State = m.network.run(j.ctx, j.choice.target, s.e.profile.Probes.WANEgress, &result)
	} else {
		result.State = lanProbe(j.ctx, r, w, &result)
	}
	stop()
	m.mu.Lock()
	if err := j.ctx.Err(); err != nil {
		result.State = probeOutcome(err)
		result.Verified = false
	}
	if result.State != "uploaded" {
		j.cancel()
	}
	j.busy = false
	j.result = result
	m.mu.Unlock()
	if route != "GET /download" {
		httpx.WriteJSONStatus(w, 200, result)
	}
}

func probeOutcome(err error) string {
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	var timeout net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout() {
		return "timeout"
	}
	return "failed"
}

func lanProbe(ctx context.Context, r *http.Request, w http.ResponseWriter, res *probeResult) string {
	ctl := http.NewResponseController(w)
	deadline, _ := ctx.Deadline()
	upload := r.Method == "POST"
	interrupt := func(t time.Time) {
		if upload {
			_ = ctl.SetReadDeadline(t)
		} else {
			_ = ctl.SetWriteDeadline(t)
		}
	}
	interrupt(deadline)
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { interrupt(time.Now()); close(done) })
	defer func() {
		if !stop() {
			<-done
		}
	}()
	var err error
	if upload {
		res.Upload, err = io.CopyN(io.Discard, r.Body, probeBytes)
		if err == nil && res.Upload == probeBytes {
			return "uploaded"
		}
	} else {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(probeBytes))
		w.Header().Set("X-Accel-Buffering", "no")
		w.Header().Set("Cache-Control", "private, no-store, no-transform")
		res.Download, err = io.CopyN(w, rand.Reader, probeBytes)
		if err == nil && res.Download == probeBytes {
			res.Verified = true
			return "done"
		}
	}
	return "failed"
}
