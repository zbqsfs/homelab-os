package observe

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"homelab-agent/internal/auth"
	"homelab-agent/internal/httpx"
)

const api = "/api/v1/household"

type server struct {
	probes   probeManager
	now      func() time.Time
	e        *engine
	static   fs.FS
	login    *auth.Manager
	sessions chan struct{}
}

func handler(e *engine, static fs.FS) *server {
	return &server{now: time.Now, e: e, static: static, login: auth.NewManager(e.profile.DataDir), sessions: make(chan struct{}, 4)}
}
func (s *server) authorizedHop(r *http.Request) bool {
	p := s.e.profile
	_, ip := httpx.DirectPeerIP(r)
	if !ip.IsLoopback() || !slices.Contains(p.Site.AllowedHosts, r.Host) || r.Header.Get("X-Forwarded-Proto") != "https" ||
		!slices.Contains(p.Clients, r.Header.Get("X-Forwarded-For")) || len(r.Header.Values("Authorization")) > 0 {
		return false
	}
	for _, h := range []string{"X-Forwarded-Proto", "X-Forwarded-For", auth.ProxyHeaderName} {
		if len(r.Header.Values(h)) != 1 {
			return false
		}
	}
	origin := r.Header.Get("Origin")
	if len(r.Header.Values("Origin")) > 1 || (origin != "" || r.Method == "POST") && origin != "https://"+r.Host {
		return false
	}
	navigation := r.Method == "GET" && (r.URL.Path == "/" || r.URL.Path == "/index.html") && r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document"
	if site := r.Header.Get("Sec-Fetch-Site"); !navigation && site != "" && site != "same-origin" && site != "none" {
		return false
	}
	raw, err := privateFile(p.DataDir, "auth.json")
	if err != nil {
		return false
	}
	cfg, err := checkAuth(raw)
	if err != nil || !s.login.VerifyProxyHeader(cfg, r) {
		return false
	}
	return s.login.VerifyProxyHeader(s.login.CurrentConfig(time.Now()), r)
}
func reject(w http.ResponseWriter, code int) {
	httpx.WriteJSONStatus(w, code, map[string]any{"ok": false, "error": http.StatusText(code)})
}
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	if r.Context().Err() != nil {
		reject(w, 503)
		return
	}
	if !s.authorizedHop(r) {
		reject(w, 403)
		return
	}
	p := r.URL.Path
	if r.URL.RawPath != "" || r.URL.RawQuery != "" || path.Clean(p) != p || strings.Contains(p, "\\") {
		reject(w, 403)
		return
	}
	if r.Method != "GET" && r.Method != "POST" && r.Method != "HEAD" {
		reject(w, 405)
		return
	}
	if !strings.HasPrefix(p, "/api/") {
		if r.Method == "POST" || !s.asset(w, r) {
			reject(w, 403)
		}
		return
	}
	if r.Method == "POST" {
		ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		upload := p == probePath+"/upload"
		if err != nil || upload && ct != "application/octet-stream" || !upload && ct != "application/json" {
			reject(w, 415)
			return
		}
		limit := int64(4096)
		if upload {
			limit = probeBytes
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
	}
	deps := auth.Deps{}
	switch p {
	case "/api/v1/auth/login":
		select {
		case s.sessions <- struct{}{}:
			defer func() { <-s.sessions }()
		default:
			reject(w, 429)
			return
		}
		s.login.HandleLogin(w, r, deps)
		return
	case "/api/v1/auth/status":
		s.login.HandleStatus(w, r, deps)
		return
	case "/api/v1/auth/logout":
		s.e.mu.Lock()
		ready := s.e.hist.ready
		s.e.mu.Unlock()
		if ready() != nil {
			reject(w, 503)
			return
		}
		if r.Method == "POST" && s.login.Evaluate(r, deps).Method == "cookie" {
			s.probes.stop()
		}
		s.login.HandleLogout(w, r, deps)
		return
	}
	dec := s.login.Evaluate(r, deps)
	if !dec.Authenticated || !dec.AuthEnabled || dec.Method != "cookie" {
		reject(w, 401)
		return
	}
	if p == probePath || strings.HasPrefix(p, probePath+"/") {
		s.e.mu.Lock()
		failed, ready := s.e.storageError, s.e.hist.ready
		s.e.mu.Unlock()
		if failed || ready() != nil {
			reject(w, 503)
			return
		}
		s.probe(w, r)
		return
	}
	if r.Method == "GET" && p == api+"/stream" {
		s.stream(w, r)
		return
	}
	s.serveData(w, r)
}
func (s *server) asset(w http.ResponseWriter, r *http.Request) bool {
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "" {
		name = "index.html"
	}
	if !(fs.ValidPath(name) && (strings.HasPrefix(name, "assets/") || slices.Contains([]string{"index.html", "sw.js", "manifest.json", "manifest-en.json", "favicon.svg", "apple-touch-icon.png", "pwa-192.png", "pwa-512.png", "pwa-maskable-512.png", "china-telecom.svg", "favicon.ico"}, name))) {
		return false
	}
	data, err := fs.ReadFile(s.static, name)
	if err != nil {
		return false
	}
	if name == "index.html" {
		data = bytes.Replace(data, []byte("<head>"), []byte(`<head><meta name="homelab-profile" content="observe">`), 1)
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
	return true
}

func decode(r *http.Request, v any) bool {
	b, err := io.ReadAll(r.Body)
	return err == nil && strict(b, v) == nil
}
func (s *server) serveData(w http.ResponseWriter, r *http.Request) {
	now := s.now()
	e := s.e
	var data []byte
	var pref preference
	var request intent
	route := r.Method + " " + r.URL.Path
	if route == "POST "+api+"/preferences" && !decode(r, &pref) || route == "POST "+api+"/preview" && !decode(r, &request) {
		reject(w, 400)
		return
	}
	status := http.StatusOK
	func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		var response any
		switch route {
		case "GET " + api:
			snapshot := e.snapshot(now)
			if e.profile.Mode == "probe" {
				snapshot["probeEnabled"] = len(s.probeChoices(r)) > 0
			}
			response = snapshot
		case "GET /api/v1/health":
			response = map[string]any{"mode": e.profile.Mode, "paused": e.hist.paused, "ok": !e.storageError, "sampledAt": e.meter.live.Time}
		case "GET " + api + "/export":
			// Do not export identifiers, destinations, labels, or the event stream.
			states := map[string]string{}
			for id, x := range e.entries {
				states[id] = x.Status
			}
			response = map[string]any{"sources": states, "hours": e.hist.hours, "devices": len(e.view.Devices), "services": len(e.view.Services)}
		case "POST " + api + "/preferences":
			if err := e.preference(pref, now); err != nil {
				status = 400
				if err != invalid {
					status = 503
				}
				return
			}
			response = map[string]bool{"ok": true}
		case "POST " + api + "/preview":
			plan, ok := e.preview(request)
			if !ok {
				status = 400
				return
			}
			response = plan
		default:
			status = 403
			return
		}
		var err error
		data, err = json.Marshal(response)
		if err != nil {
			status = 500
		}
	}()
	if status != 200 {
		reject(w, status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if route == "GET "+api+"/export" {
		w.Header().Set("Content-Disposition", `attachment; filename="summary.json"`)
	}
	w.Write(data)
}

// SSE contains a freshness hint only. It never initiates a remote read.
func (s *server) stream(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	ctl := http.NewResponseController(w)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for range 6 {
		if !s.authorizedHop(r) || s.login.Evaluate(r, auth.Deps{}).Method != "cookie" {
			return
		}
		s.e.mu.Lock()
		ms := s.e.meter.live.Time
		s.e.mu.Unlock()
		b, _ := json.Marshal(ms)
		if _, err := io.WriteString(w, "event: sample\ndata: "+string(b)+"\n\n"); err != nil || ctl.Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
	}
}

func staticRoot(dir string) (*os.Root, error) { return os.OpenRoot(dir) }
