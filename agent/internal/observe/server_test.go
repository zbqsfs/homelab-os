package observe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"homelab-agent/internal/auth"
)

type cancelOnFlush struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (w cancelOnFlush) Flush() {
	w.ResponseRecorder.Flush()
	w.cancel()
}

func TestEntryAndIsolation(t *testing.T) {
	e := fixture(t)
	p := e.profile
	a, err := auth.BuildConfig("SyntheticOnly!89", nil)
	must(t, err)
	authPath := filepath.Join(p.DataDir, "auth.json")
	write := func(data []byte) { must(t, os.WriteFile(authPath, data, 0600)) }
	assets := fstest.MapFS{"index.html": {Data: []byte("<html><head></head></html>")}, "private": {Data: []byte("do-not-serve")}}
	s := handler(e, assets)
	var cookie *http.Cookie
	send := func(method, path, body string, edit func(*http.Request)) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://console.home.example"+path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:23890"
		req.Header.Set("X-Forwarded-For", p.Clients[0])
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set(auth.ProxyHeaderName, a.ProxySecretHex)
		if method == "POST" {
			req.Header.Set("Origin", "https://console.home.example")
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if edit != nil {
			edit(req)
		}
		w := httptest.NewRecorder()
		if path == api+"/stream" {
			ctx, stop := context.WithCancel(req.Context())
			defer stop()
			s.ServeHTTP(cancelOnFlush{w, stop}, req.WithContext(ctx))
		} else {
			s.ServeHTTP(w, req)
		}
		return w
	}
	get := func(path string) *httptest.ResponseRecorder { return send("GET", path, "", nil) }
	for _, d := range []string{"", "{", `{"enabled":false}`} {
		if d != "" {
			write([]byte(d))
		}
		if get(api).Code != 403 {
			t.Fatal("unprotected auth")
		}
	}
	write(encoded(t, a))
	if get(api).Code != 401 || !strings.Contains(get("/").Body.String(), "homelab-profile") {
		t.Fatal("missing profile or login")
	}
	login := send("POST", "/api/v1/auth/login", `{"password":"SyntheticOnly!89"}`, nil)
	if login.Code != 200 || len(login.Result().Cookies()) != 1 {
		t.Fatalf("login %d", login.Code)
	}
	cookie = login.Result().Cookies()[0]
	if !cookie.Secure || !cookie.HttpOnly || get(api).Code != 200 {
		t.Fatal("session")
	}
	for _, edit := range []func(*http.Request){
		func(r *http.Request) { r.Host = "bad.example" },
		func(r *http.Request) { r.RemoteAddr = "[2001:db8::f]:4281" },
		func(r *http.Request) { r.Header.Set("Origin", "null") },
		func(r *http.Request) { r.Header.Set("X-Forwarded-For", "192.0.2.15, 192.0.2.101") },
		func(r *http.Request) { r.Header.Set("X-Forwarded-For", "2001:db8::5") },
		func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "http") },
		func(r *http.Request) { r.Header.Set("X-HL-Proxy", "bogus") },
		func(r *http.Request) { r.Header.Set("Authorization", "Bearer ignored") },
		func(r *http.Request) {
			r.Header.Set("Upgrade", "websocket")
			r.Header.Set("Sec-Fetch-Site", "cross-site")
		},
	} {
		if send("GET", api, "", edit).Code != 403 {
			t.Fatal("invalid hop accepted")
		}
	}
	for _, r := range []string{"/mcp", "/private", "/api/v1/control/prepare", "/api/v1/nikki/rules", "/api/v1/speedtest", "/api/v1/docker", "/api/v1/recovery", "/api/v1/auth/password", "/api/v1/files/list", "/api/v1/ai/overview", "/api/v1/auth/tokens", "/api/v1/../household", "/assets/../auth.json", "/api/v1/lan-speed/down", "/api/v1/notify", "/api/v1/system/ota"} {
		for _, v := range []string{"GET", "POST", "PUT", "DELETE"} {
			if send(v, r, "{}", nil).Code < 400 {
				t.Fatalf("%s %s allowed", v, r)
			}
		}
	}
	post := func(path, body string) *httptest.ResponseRecorder { return send("POST", api+path, body, nil) }
	for k := range scopes {
		b := post("/preview", string(encoded(t, intent{p.Protected[0], k})))
		if b.Code != 200 || !strings.Contains(b.Body.String(), `"allowed":false`) || !strings.Contains(b.Body.String(), "protected") {
			t.Fatalf("unsafe preview %s", k)
		}
	}
	exp := get(api + "/export")
	for _, key := range []string{"home.example", "192.0.2.", "02:00:", "Synthetic", a.ProxySecretHex, "Edge B", "Library", "session"} {
		if strings.Contains(exp.Body.String(), key) {
			t.Fatal("sensitive export")
		}
	}
	if exp.Code != 200 || strings.Contains(get(api).Body.String(), a.ProxySecretHex) {
		t.Fatal("export or secret")
	}
	if post("/preferences", `{"clear":"traffic"}`).Code != 400 || post("/preferences", `{"paused":true,"command":"touch"}`).Code != 400 {
		t.Fatal("unsafe prefs")
	}
	if post("/preferences", `{"paused":true}`).Code != 200 || !e.hist.paused || len(e.view.Devices) > 0 {
		t.Fatal("pause")
	}
	if post("/preferences", `{"paused":false}`).Code != 200 || e.hist.paused {
		t.Fatal("resume")
	}
	stopped := send("GET", api+"/stream", "", func(r *http.Request) { c, cancel := context.WithCancel(r.Context()); cancel(); *r = *r.WithContext(c) })
	if stopped.Code != 503 || stopped.Flushed {
		t.Fatal("accepted stream on shutdown")
	}
	stream := get(api + "/stream")
	if !stream.Flushed || !strings.Contains(stream.Body.String(), "event: sample") {
		t.Fatal("stream")
	}
	if send("POST", "/api/v1/auth/logout", "{}", nil).Code != 200 || get(api).Code != 401 {
		t.Fatal("session revoked")
	}
	write([]byte("{"))
	if get(api).Code != 403 {
		t.Fatal("corrupt on reload")
	}
}
func TestPrivateConfig(t *testing.T) {
	p := testProfile(t)
	if !p.unchanged() {
		t.Fatal("new profile changed")
	}
	if err := p.Serve(t.Context(), "0.0.0.0:4180", "dist", ""); err == nil {
		t.Fatal("wildcard listener")
	}
	path := filepath.Join(p.DataDir, "observe.json")
	raw, e := os.ReadFile(path)
	must(t, e)
	for _, op := range []func(*Profile){
		func(p *Profile) { p.Mode = "control" },
		func(p *Profile) { p.Clients = []string{"0.0.0.0/0"} },
		func(p *Profile) {
			p.Sources["ips"] = Source{Origin: "https://nav.example/api/services", Address: "192.0.2.10", Credential: "", Interval: 10, TTL: 30, Timeout: 2}
		},
		func(p *Profile) {
			p.Sources["nav"] = Source{Origin: "https://example.invalid", Address: "198.51.100.2", Credential: "", Interval: 10, TTL: 30, Timeout: 2}
		},
		func(p *Profile) {
			p.Sources["status"] = Source{Origin: "https://nav.example", Address: "192.0.2.10", Credential: "MIHOMO_SECRET", Interval: 10, TTL: 30, Timeout: 2}
		},
		func(p *Profile) {
			p.Topology = json.RawMessage(`{"nodes":[{"id":"a","kind":"vm","name":"a","parentId":"a"}]}`)
		},
		func(p *Profile) { p.Links["ac"] = "javascript:void(0)" },
	} {
		var q Profile
		must(t, json.Unmarshal(raw, &q))
		op(&q)
		must(t, os.WriteFile(path, encoded(t, q), 0600))
		if _, err := Load(p.DataDir); err == nil || p.unchanged() {
			t.Fatal("invalid config accepted")
		}
	}
	must(t, os.WriteFile(path, raw, 0600))
	must(t, os.Chmod(path, 0644))
	if _, err := Load(p.DataDir); err == nil {
		t.Fatal("public config")
	}
	must(t, os.Remove(path))
	if _, err := Load(p.DataDir); err == nil {
		t.Fatal("missing config")
	}
}

func TestReadOnlyDispatch(t *testing.T) {
	e := fixture(t)
	p := e.profile
	p.Sources = map[string]Source{"wan": p.Sources["wan"], "devices": p.Sources["devices"]}
	var calls []string
	rd, err := newReader("http://127.0.0.1:9090")
	must(t, err)
	rd.command = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		calls = append(calls, bin+" "+strings.Join(args, " "))
		if bin == "/bin/ubus" {
			return []byte(`{"device":"eth9","l3_device":"pppoe-current","up":true,"proto":"pppoe"}`), nil
		}
		return nil, errors.New("no ledger")
	}
	rd.readFile = func(path string) ([]byte, error) {
		if !strings.HasPrefix(path, "/sys/class/net/eth9/") && !strings.HasPrefix(path, "/sys/class/net/pppoe-current/") {
			t.Fatalf("unexpected read %s", path)
		}
		return []byte("1000"), nil
	}
	for range 2 {
		for _, id := range []string{"wan", "devices"} {
			b, err := rd.fetch(t.Context(), id, p.Sources[id])
			if id == "wan" && (err != nil || !strings.Contains(string(b), "eth9")) {
				t.Fatal("wan")
			}
		}
	}
	if !slices.Equal(calls, []string{"/bin/ubus call network.interface.wan status", "/usr/sbin/nlbw -c json -g mac,ip", "/bin/ubus call network.interface.wan status", "/usr/sbin/nlbw -c json -g mac,ip"}) {
		t.Fatal(calls)
	}
	if rd.value("../../etc", "speed") != "" {
		t.Fatal("path")
	}
	t.Log(calls)
}

func TestSourceDenyAndNoRedirect(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer synthetic" {
			t.Error("incorrect header or method")
		}
		switch r.URL.Path {
		case "/version":
			w.WriteHeader(401)
		case "/configs":
			http.Redirect(w, r, "/other", 302)
		default:
			t.Error("redirect followed")
		}
	}))
	defer srv.Close()
	rd, err := newReader(srv.URL)
	must(t, err)
	src := Source{Credential: "MIHOMO_SECRET", TTL: 20, Timeout: 1, Interval: 10}
	t.Setenv(src.Credential, "")
	if _, err := rd.fetch(t.Context(), "version", src); !errors.Is(err, denied) || requests.Load() != 0 {
		t.Fatal("missing credential")
	}
	t.Setenv(src.Credential, "synthetic")
	x := entry{sourceState: sourceState{ID: "version"}}
	b, err := rd.fetch(t.Context(), "version", src)
	x.accept(src, b, err, instant)
	if x.Status != "denied" {
		t.Fatal("401")
	}
	if _, err := rd.fetch(t.Context(), "configs", src); err == nil || requests.Load() != 2 {
		t.Fatal("unsafe redirect")
	}
	if _, err := newReader("http://192.0.2.18:1234"); err == nil {
		t.Fatal("external origin")
	}
}

func TestCommandLimit(t *testing.T) {
	var b limitedBuffer
	src := struct{ io.Reader }{bytes.NewReader(make([]byte, maxBody+1))}
	if _, err := io.Copy(&b, src); !errors.Is(err, invalid) || b.buf.Len() > maxBody {
		t.Fatal("output was not bounded")
	}
}
func TestWithdrawDeviceWhileLedgerIsCached(t *testing.T) {
	e := demo(t)
	if len(e.meter.traffic) == 0 {
		t.Fatal("fixture")
	}
	for _, id := range []string{"ips", "ac"} {
		e.entries[id].Status = "unavailable"
	}
	e.refresh(instant.Add(1))
	if len(e.meter.traffic) > 0 || len(e.meter.byAddress) > 0 {
		t.Fatal("expired device association")
	}
}
