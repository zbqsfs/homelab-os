package managed

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func example(kind string) Target {
	x := Target{Kind: kind, Credential: "HL_MANAGED_" + strings.ToUpper(kind) + "_TOKEN", Address: "192.0.2.41", Port: 443, Host: "lab.example"}
	switch kind {
	case "ha":
		x.ID = "light.lab"
	case "pve":
		x.ID, x.Node, x.NonCritical, x.Port = "101", "lab", true, 8006
	case "nas":
		x.ID, x.NonCritical = strings.Repeat("a", 64), true
	case "mihomo":
		x.Host, x.Address, x.Port, x.ID, x.Choices = "", "127.0.0.1", 9090, "测试 线路", []string{"A", "B"}
	}
	return x
}

type step struct {
	method, path, request string
	code                  int
	reply                 string
}

func get(path, body string) step { return step{"GET", path, "", 200, body} }

func play(t *testing.T, x Target, steps ...step) session {
	t.Helper()
	auth := "Bearer lab-secret"
	if x.Kind == "pve" {
		t.Setenv(x.Credential, "worker@pve!lab=lab-secret")
		auth = "PVEAPIToken=worker@pve!lab=lab-secret"
	} else {
		t.Setenv(x.Credential, "lab-secret")
	}
	s, err := x.session()
	if err != nil {
		t.Fatal(err)
	}
	tr := s.rt.(*http.Transport)
	if tr.Proxy != nil || tr.TLSClientConfig.InsecureSkipVerify || !tr.DisableKeepAlives || tr.DialContext == nil {
		t.Fatal("unrestricted client")
	}
	t.Cleanup(func() {
		if len(steps) != 0 {
			t.Errorf("missing %d requests", len(steps))
		}
	})
	s.rt = transportFunc(func(r *http.Request) (*http.Response, error) {
		if len(steps) == 0 {
			t.Fatalf("unexpected request %s", r.Method)
		}
		want := steps[0]
		steps = steps[1:]
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		origin := fmt.Sprintf("https://lab.example:%d", x.Port)
		if x.Kind == "mihomo" {
			origin = "http://127.0.0.1:9090"
		}
		if r.Method != want.method || r.URL.String() != origin+want.path || string(body) != want.request || r.Header.Get("Authorization") != auth {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if x.Kind == "nas" && r.Method == "POST" && r.Header.Get("If-Match") != `"generation-3"` {
			t.Fatal("missing precondition")
		}
		if want.code == 0 {
			return nil, errors.New("private lab-secret error")
		}
		resp := &http.Response{StatusCode: want.code, Body: io.NopCloser(strings.NewReader(want.reply)), Header: http.Header{}}
		if x.Kind == "nas" && r.Method == "GET" {
			resp.Header.Set("ETag", `"generation-3"`)
		}
		if want.code == 302 {
			resp.Header.Set("Location", "https://other.example/")
		}
		return resp, nil
	})
	return s
}

// Simulated exchanges contain every permitted write, including explicit undo.
// All responses are in memory. No listener, network or credentials are needed.
func exchange(x Target, undo bool) (string, string, []step) {
	before, after := "stopped", "running"
	switch x.Kind {
	case "ha":
		before, after = "off", "on"
	case "mihomo":
		before, after = "A", "B"
	}
	if undo {
		before, after = after, before
	}
	var steps []step
	switch x.Kind {
	case "ha":
		state := func(v string) step { return get("/api/states/"+x.ID, `{"entity_id":"`+x.ID+`","state":"`+v+`"}`) }
		domain, _, _ := strings.Cut(x.ID, ".")
		steps = []step{state(before), {"POST", "/api/services/" + domain + "/turn_" + after, `{"entity_id":"` + x.ID + `"}`, 200, "[]"}, state(after)}
	case "nas":
		path := "/v1/containers/" + x.ID
		action := "start"
		if undo {
			action = "stop"
		}
		state := func(v string) step { return get(path, `{"id":"`+x.ID+`","nonCritical":true,"state":"`+v+`"}`) }
		steps = []step{state(before), {"POST", path + "/" + action, "", 204, ""}, state(after)}
	case "mihomo":
		path := "/proxies/" + url.PathEscape(x.ID)
		state := func(v string) step {
			return get(path, `{"name":"测试 线路","type":"Selector","now":"`+v+`","all":["A","B"]}`)
		}
		steps = []step{state(before), {"PUT", path, `{"name":"` + after + `"}`, 204, ""}, state(after)}
	case "pve":
		action, body := "start", ""
		if undo {
			action, body = "shutdown", "forceStop=0&timeout=30"
		}
		upid := "UPID:lab:00001001:00002002:00003003:qm" + action + ":101:worker@pve!lab:"
		path := "/api2/json/nodes/lab/qemu/101/status/"
		state := func(v string) step { return get(path+"current", `{"data":{"vmid":101,"status":"`+v+`"}}`) }
		task := get("/api2/json/nodes/lab/tasks/"+url.PathEscape(upid)+"/status", `{"data":{"upid":"`+upid+`","status":"stopped","exitstatus":"OK"}}`)
		steps = []step{state(before), {"POST", path + action, body, 200, `{"data":"` + upid + `"}`}, task, state(after)}
	}
	return before, after, steps
}

func TestManagedSingleTargetAndUndo(t *testing.T) {
	sw := example("ha")
	sw.ID = "switch.bench"
	for _, x := range []Target{example("ha"), sw, example("pve"), example("nas"), example("mihomo")} {
		t.Run(x.Kind, func(t *testing.T) {
			a, b, forward := exchange(x, false)
			_, _, back := exchange(x, true)
			s := play(t, x, append(forward, back...)...)
			if err := s.change(t.Context(), a, b); err != nil {
				t.Fatal(err)
			}
			if err := s.change(t.Context(), b, a); err != nil {
				t.Fatal(err)
			}
			// Another operator already restored the original state.
			s = play(t, x, forward[0])
			if err := s.change(t.Context(), b, a); err != ErrConflict {
				t.Fatalf("concurrent edit: %v", err)
			}
			// A lost acknowledgement must not cause a retry.
			lost := forward[1]
			lost.code = 0
			s = play(t, x, forward[0], lost)
			if err := s.change(t.Context(), a, b); err != ErrUncertain {
				t.Fatalf("lost acknowledgement: %v", err)
			}
			forward[len(forward)-1] = forward[0]
			s = play(t, x, forward...)
			if err := s.change(t.Context(), a, b); err != ErrUncertain {
				t.Fatalf("unchanged readback: %v", err)
			}
		})
	}
}

func TestManagedRefusals(t *testing.T) {
	for _, tc := range []struct{ kind, bad string }{
		{"ha", `{"entity_id":"light.lab","state":"on","attributes":{"entity_id":["light.grouped"]}}`},
		{"ha", `{"entity_id":"light.other","state":"on"}`},
		{"ha", `{"entity_id":"light.lab","state":"unavailable"}`},
		{"pve", `{"data":{"vmid":"102","status":"running"}}`},
		{"pve", `{"data":{"vmid":101,"status":"running","qmpstatus":"paused"}}`},
		{"pve", `{"data":{"vmid":101,"status":"running","lock":"migrate"}}`},
		{"nas", `{"id":"` + strings.Repeat("a", 64) + `","state":"running","nonCritical":false}`},
		{"mihomo", `{"name":"测试 线路","type":"URLTest","now":"A","all":["A","B"]}`},
		{"mihomo", `{"name":"测试 线路","type":"Selector","now":"A","all":["A"]}`},
		{"ha", strings.Repeat("x", maxResponse+1)},
	} {
		x := example(tc.kind)
		a, b, steps := exchange(x, false)
		steps[0].reply = tc.bad
		s := play(t, x, steps[0])
		if err := s.change(t.Context(), a, b); err != ErrUnavailable {
			t.Fatalf("%s: %v", x.Kind, err)
		}
	}
	x := example("nas")
	a, b, steps := exchange(x, false)
	steps[1].code = 412
	if err := play(t, x, steps[:2]...).change(t.Context(), a, b); err != ErrConflict {
		t.Fatal(err)
	}
	for _, code := range []int{302, 401, 403, 503} {
		steps[0].code = code
		steps[0].reply = "private lab-secret"
		if err := play(t, x, steps[0]).change(t.Context(), a, b); err != ErrUnavailable {
			t.Fatal(err)
		}
	}
}

func TestManagedPVEUnconfirmed(t *testing.T) {
	x := example("pve")
	for _, bad := range []string{`{"data":"https://other.example/"}`, `{"data":"UPID:lab:00001001:00002002:00003003:qmstart:102:worker@pve!lab:"}`} {
		a, b, steps := exchange(x, false)
		steps[1].reply = bad
		if err := play(t, x, steps[:2]...).change(t.Context(), a, b); err != ErrUncertain {
			t.Fatal(err)
		}
	}
	a, b, steps := exchange(x, false)
	steps[2].reply = strings.Replace(steps[2].reply, "OK", "failed", 1)
	if err := play(t, x, steps[:3]...).change(t.Context(), a, b); err != ErrUncertain {
		t.Fatal(err)
	}
	steps[2].reply = strings.Replace(steps[2].reply, "stopped", "running", 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := play(t, x, steps[:3]...)
	base := s.rt
	s.rt = transportFunc(func(r *http.Request) (*http.Response, error) {
		resp, err := base.RoundTrip(r)
		if strings.Contains(r.URL.Path, "/tasks/") {
			cancel()
		}
		return resp, err
	})
	if err := s.change(ctx, a, b); err != ErrUncertain {
		t.Fatal(err)
	}
}

func TestManagedValidation(t *testing.T) {
	for _, kind := range []string{"ha", "pve", "nas", "mihomo", "docker"} {
		x := example(kind)
		for _, edit := range []func(*Target){
			func(z *Target) { z.ID = "../all" },
			func(z *Target) { z.Credential = "EXTERNAL_AUTH" },
			func(z *Target) { z.Address = "203.0.113.12" },
			func(z *Target) { z.Host = "https://other.example/" },
			func(z *Target) { z.Port = 0 },
			func(z *Target) { z.Node = "lab/../" },
			func(z *Target) { z.NonCritical = !z.NonCritical },
			func(z *Target) { z.Choices = []string{"A", "A"} },
		} {
			bad := x
			edit(&bad)
			if bad.Validate() != ErrInvalid || bad.Allows("A") {
				t.Fatalf("unsafe %s", kind)
			}
			if _, err := bad.State(t.Context()); err != ErrInvalid {
				t.Fatal(err)
			}
		}
		if kind == "docker" {
			continue
		}
		t.Setenv(x.Credential, "")
		if _, err := x.State(t.Context()); err != ErrUnavailable {
			t.Fatal(err)
		}
		t.Setenv(x.Credential, "untrusted\r\nheader")
		if err := x.Change(t.Context(), "on", "off"); err != ErrUnavailable {
			t.Fatal(err)
		}
		s := play(t, x)
		if err := s.change(t.Context(), "start", "reboot"); err != ErrInvalid {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := x.State(ctx); err != ErrUnavailable {
			t.Fatal(err)
		}
	}
}
