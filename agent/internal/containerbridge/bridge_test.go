package containerbridge

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

var (
	testID    = strings.Repeat("c", 64)
	testToken = strings.Repeat("only-for-tests", 3)
	testPath  = "/v1/containers/" + testID
)

const projected = `{"id":"%s","status":"%s","started":"2025-10-01T10:25:00Z","finished":"2025-10-01T10:30:00Z","restartCount":0,"label":"noncritical","restartPolicy":"no","autoRemove":false,"privileged":false}`

func settings(t *testing.T) Config {
	t.Setenv("HL_MANAGED_NAS_TOKEN", testToken)
	return Config{Host: "lab.example", Address: "192.0.2.41", Client: "192.0.2.42", Port: 9443, Containers: []string{testID}}
}

func build(t *testing.T, run func(context.Context, ...string) ([]byte, error)) *handler {
	t.Helper()
	h, err := New(settings(t), docker{run: run})
	if err != nil {
		t.Fatal(err)
	}
	return h.(*handler)
}

func request(method, path, tag string) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	r.Host = "lab.example:9443"
	r.TLS = &tls.ConnectionState{Version: tls.VersionTLS13}
	r.RemoteAddr = "192.0.2.42:8123"
	r.Header.Set("Authorization", "Bearer "+testToken)
	if tag != "" {
		r.Header.Set("If-Match", tag)
	}
	return r
}

func check(t *testing.T, h *handler, r *http.Request, code int) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != code {
		t.Fatalf("wanted %d got %d", code, w.Code)
	}
	if code != 200 && w.Body.Len() != 0 {
		t.Fatal("unexpected detail")
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("cached")
	}
	return w
}

func TestBridgeConfig(t *testing.T) {
	v := settings(t)
	if _, err := New(v, nil); err != nil || v.ListenAddress() != "192.0.2.41:9443" {
		t.Fatal(err)
	}
	for _, edit := range []func(*Config){
		func(c *Config) { c.Containers = nil },
		func(c *Config) { c.Containers = []string{testID, testID} },
		func(c *Config) { c.Containers = []string{"shortid"} },
		func(c *Config) { c.Host = "https://lab.example" },
		func(c *Config) { c.Client = "0.0.0.0" },
		func(c *Config) { c.Client = c.Address },
		func(c *Config) { c.Address = "203.0.113.12" },
		func(c *Config) { c.Port = 2376 },
		func(c *Config) { c.Host = "192.0.2.10" },
	} {
		c := v
		edit(&c)
		if _, err := New(c, nil); err == nil {
			t.Fatal("bad bridge allowed")
		}
	}
	t.Setenv("HL_MANAGED_NAS_TOKEN", "weak")
	if _, err := New(v, nil); err == nil {
		t.Fatal("weak token allowed")
	}
}

func TestBridgeBoundaries(t *testing.T) {
	h := build(t, func(context.Context, ...string) ([]byte, error) { t.Fatal("unexpected CLI"); return nil, nil })
	for _, edit := range []func(*http.Request){
		func(r *http.Request) { r.Header.Del("Authorization") },
		func(r *http.Request) { r.Header.Set("Authorization", "Bearer wrong") },
		func(r *http.Request) { r.Header.Add("Authorization", "Bearer other") },
		func(r *http.Request) { r.Header.Set("X-Forwarded-For", "192.0.2.42") },
		func(r *http.Request) { r.Header.Set("Origin", "https://lab.example") },
		func(r *http.Request) { r.RemoteAddr = "192.0.2.99:8123" },
		func(r *http.Request) { r.Host = "lab.example:9444" },
		func(r *http.Request) { r.TLS = nil },
	} {
		r := request("GET", testPath, "")
		edit(r)
		check(t, h, r, 403)
	}
	for _, bad := range []string{testPath + "/exec", testPath + "/stop/extra", testPath + "/restart", "/v1/containers/" + strings.Repeat("b", 64) + "/stop", "/v1/containers/--all/start"} {
		check(t, h, request("POST", bad, "*"), 404)
	}
	check(t, h, request("GET", "/_ping", ""), 400)
	check(t, h, request("GET", testPath+"?args=overrides", ""), 400)
	check(t, h, request("POST", testPath+"/%73tart", "*"), 400)
	check(t, h, request("POST", testPath+"/start", ""), 428)
	r := request("POST", testPath+"/stop", "*")
	r.ContentLength = 5
	check(t, h, r, 400)
	h.mu.Lock()
	check(t, h, request("GET", testPath, ""), 503)
	h.mu.Unlock()
}

func TestBridgeInspectOnlySafeObjects(t *testing.T) {
	raw := fmt.Sprintf(projected, testID, "running")
	for _, change := range [][2]string{
		{"noncritical", "critical"}, {testID, strings.Repeat("b", 64)},
		{"running", "paused"}, {"running", "restarting"}, {"running", "created"},
		{`"autoRemove":false`, `"autoRemove":true`}, {`"privileged":false`, `"privileged":true`},
		{`"no"`, `"always"`}, {"2025", "bad-date"}, {"10:30", "invalid"},
	} {
		h := build(t, func(ctx context.Context, args ...string) ([]byte, error) {
			if args[0] != "inspect" {
				t.Fatal("mutation attempted")
			}
			return []byte(strings.Replace(raw, change[0], change[1], 1)), nil
		})
		check(t, h, request("GET", testPath, ""), 503)
		check(t, h, request("POST", testPath+"/stop", "*"), 503)
	}
}
func TestBridgeCommands(t *testing.T) {
	state := "exited"
	writes := 0
	h := build(t, func(ctx context.Context, args ...string) ([]byte, error) {
		switch args[0] {
		case "inspect":
			if !slices.Equal(args, []string{"inspect", "--type=container", "--format", inspectFormat, testID}) || strings.Contains(inspectFormat, ".Env") {
				t.Fatal("unbounded inspect")
			}
			return fmt.Appendf(nil, projected, testID, state), nil
		case "start":
			if !slices.Equal(args, []string{"start", testID}) {
				t.Fatal("unexpected start arguments")
			}
			state = "running"
		case "stop":
			if !slices.Equal(args, []string{"stop", "--time", "-1", testID}) {
				t.Fatal("unexpected stop arguments")
			}
			state = "exited"
		default:
			t.Fatal("unexpected command")
		}
		writes++
		return []byte(testID + "\n"), nil
	})
	w := check(t, h, request("GET", testPath, ""), 200)
	if w.Body.String() != `{"id":"`+testID+`","state":"stopped","nonCritical":true}` {
		t.Fatal("extra fields")
	}
	tag := w.Header().Get("ETag")
	for _, bad := range []string{"*", "W/" + tag, "invalid", tag + "," + tag} {
		check(t, h, request("POST", testPath+"/start", bad), 412)
	}
	check(t, h, request("POST", testPath+"/stop", tag), 412)
	check(t, h, request("POST", testPath+"/start", tag), 204)
	check(t, h, request("POST", testPath+"/stop", tag), 412)
	tag = check(t, h, request("GET", testPath, ""), 200).Header().Get("ETag")
	check(t, h, request("POST", testPath+"/stop", tag), 204)
	if writes != 2 {
		t.Fatalf("unexpected writes %d", writes)
	}
}
func TestBridgeAmbiguousOutcomeBlocksNextWrite(t *testing.T) {
	for _, fail := range []bool{false, true} {
		writes := 0
		h := build(t, func(ctx context.Context, args ...string) ([]byte, error) {
			if args[0] == "inspect" {
				return fmt.Appendf(nil, projected, testID, "running"), nil
			}
			writes++
			if fail {
				return nil, errors.New("private diagnostic")
			}
			return []byte(testID), nil // command returned but inspect still reports running
		})
		tag := check(t, h, request("GET", testPath, ""), 200).Header().Get("ETag")
		for range 2 {
			check(t, h, request("POST", testPath+"/stop", tag), 503)
		}
		if writes != 1 {
			t.Fatal("automatic retry")
		}
	}
	b := &bounded{}
	if _, err := io.Copy(b, strings.NewReader(strings.Repeat("x", 4096))); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Write([]byte("x")); err == nil {
		t.Fatal("uncapped output")
	}
	d := docker{}
	if _, err := d.Inspect(t.Context(), "--help"); err == nil {
		t.Fatal("unvalidated id")
	}
	if err := d.SetRunning(t.Context(), "--help", true); err == nil {
		t.Fatal("unvalidated id")
	}
}
