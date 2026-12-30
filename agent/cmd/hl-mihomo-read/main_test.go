package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const fixtureID = "not-a-visible-id"

func example() map[string]string {
	return map[string]string{
		"version":     `{"version":"Mihomo Meta v1.0","private":"hide-me"}`,
		"configs":     `{"mode":"RULE","secret":"hide-me","dns":{"nameservers":["hide-me"]}}`,
		"proxies":     `{"proxies":{"GROUP":{"type":"Selector","now":"NODE","all":["NODE"],"server":"hide-me"},"NODE":{"type":"Direct","alive":true,"provider":"hide-me","history":[{"delay":25},{"delay":36,"time":"hide-me"}]}}}`,
		"connections": `{"uploadTotal":123,"downloadTotal":456,"connections":[{"id":"not-a-visible-id","metadata":{"sourceIP":"::ffff:192.0.2.10","network":"TCP","host":"hide-me","destinationIP":"192.0.2.1"},"chains":["NODE","GROUP"],"upload":7,"download":11,"start":"2020-01-01T12:04:52+08:00","rule":"hide-me"}]}`,
	}
}
func sample(x map[string]string) ([]byte, error) {
	return project(1800000000000, func(s string) ([]byte, error) { return []byte(x[s]), nil }, []byte("hide-me"))
}
func TestLeastDisclosure(t *testing.T) {
	b, e := sample(example())
	if e != nil {
		t.Fatal(e)
	}
	var p projectionV1
	if json.Unmarshal(b, &p) != nil || p.Configs.Mode != "rule" || p.Version.Version == "" || len(p.Proxies.Proxies["NODE"].History) != 1 || *p.Proxies.Proxies["NODE"].History[0].Delay != 36 || len(p.Connections.Connections) != 1 {
		t.Fatal("missing data")
	}
	f := p.Connections.Connections[0]
	if f.Metadata.SourceIP != "192.0.2.10" || f.Metadata.Network != "tcp" || len(f.ID) != 32 || len(f.Chains) != 2 || f.Start != "2020-01-01T04:04:52Z" || *f.Download != 11 {
		t.Fatal("flow")
	}
	for _, bad := range []string{fixtureID, "hide-me", "secret", "destinationIP", "host", "server", "provider", "private", "nameservers", "\"delay\":25"} {
		if bytes.Contains(b, []byte(bad)) {
			t.Fatal("leak", bad)
		}
	}
	id := credentials{}
	signed := id.sign(b)
	if !ed25519.Verify(id.public(), append([]byte(contextTag), signed[64:]...), signed[:64]) || ed25519.Verify(id.public(), append([]byte("homelab-projection-v1\x00ha\x00"), signed[64:]...), signed[:64]) {
		t.Fatal("domain")
	}
}
func TestBadFrame(t *testing.T) {
	for name := range example() {
		x := example()
		delete(x, name)
		if _, e := sample(x); e == nil {
			t.Fatal("missing", name)
		}
	}
	for _, bad := range [][2]string{
		{"version", `{"version":"hide-me"}`}, {"version", `{"version":"a","Version":"b"}`}, {"configs", `{"mode":"bad"}`},
		{"proxies", `{"proxies":{"https://private":{"type":"Direct"}}}`}, {"proxies", `{"proxies":{"name":{"type":"Direct","history":[{"delay":-42}]}}}`},
		{"connections", `{"uploadTotal":0,"downloadTotal":0}`},
		{"connections", `{"uploadTotal":1,"downloadTotal":2,"connections":[{"id":"dup","upload":3,"download":1},{"id":"dup","upload":5,"download":3}]}`},
		{"connections", `{"uploadTotal":1,"downloadTotal":2,"connections":[{"id":"k","metadata":{"sourceIP":"hide-me"},"upload":1,"download":1}]}`},
		{"connections", `{"uploadTotal":1,"downloadTotal":2,"connections":[{"id":"k","metadata":{"network":"hide-me"},"upload":1,"download":1}]}`},
		{"configs", strings.Repeat(" ", limit+1)}, {"configs", `{"mode":"global"}{}`},
	} {
		x := example()
		x[bad[0]] = bad[1]
		if _, e := sample(x); e == nil {
			t.Fatal("accepted invalid", bad[0])
		}
	}
}

type fakeStore struct {
	id    credentials
	frame []byte
	bad   bool
}

func (s *fakeStore) read() (credentials, error) {
	if s.bad {
		return credentials{}, invalid
	}
	return s.id, nil
}
func (s *fakeStore) public() (ed25519.PublicKey, error) { return s.id.public(), nil }
func (s *fakeStore) withdraw(ed25519.PublicKey) error   { s.frame = nil; return nil }
func (s *fakeStore) publish(id credentials, b []byte) error {
	if id != s.id {
		return invalid
	}
	s.frame = b
	return nil
}
func TestWithdraw(t *testing.T) {
	s := &fakeStore{id: credentials{controller: testSettings()}}
	good := func(context.Context, settings) ([]byte, error) { return sample(example()) }
	bad := func(context.Context, settings) ([]byte, error) { return nil, invalid }
	for i := 0; i < 2; i++ {
		if poll(context.Background(), s, good, false, time.Second) != nil || len(s.frame) < 64 {
			t.Fatal("prior")
		}
		s.bad = i == 1
		if poll(context.Background(), s, bad, false, time.Second) == nil || s.frame != nil {
			t.Fatal("stale")
		}
	}
}

func TestExplicitIdle(t *testing.T) {
	for _, raw := range []string{`{"uploadTotal":0,"downloadTotal":0,"connections":null}`, `{"uploadTotal":1,"downloadTotal":2,"connections":null}`, `{"uploadTotal":1,"downloadTotal":2,"connections":[]}`} {
		x := example()
		x["connections"] = raw
		b, e := sample(x)
		if e != nil || !bytes.Contains(b, []byte(`"connections":[]`)) {
			t.Fatal("idle")
		}
	}
	for _, raw := range []string{`{"uploadTotal":0,"connections":null}`, `{"uploadTotal":1,"downloadTotal":2,"Connections":null}`, `{"uploadTotal":1,"downloadTotal":2}`} {
		x := example()
		x["connections"] = raw
		if _, e := sample(x); e == nil {
			t.Fatal("ambiguous")
		}
	}
}

func testSettings() settings {
	return settings{12345, strings.Repeat("a", 64), strings.Repeat("b", 64)}
}

func TestControllerSettings(t *testing.T) {
	s := testSettings()
	raw, _ := json.Marshal(map[string]any{"version": 1, "port": s.port, "coreSha256": s.coreHash, "uciSha256": s.uciHash})
	if got, e := decodeSettings(raw); e != nil || got != s {
		t.Fatal("valid settings")
	}
	for _, bad := range [][2]string{
		{s.coreHash, s.uciHash}, {s.coreHash, strings.Repeat("0", 64)}, {s.coreHash, strings.Repeat("A", 64)}, {s.coreHash, "x"},
		{`"port"`, `"Port"`}, {`"port"`, `"port":1,"port"`}, {`"version"`, `"host":"other.example","version"`},
		{"12345", "0"}, {"12345", "65536"}, {"12345", "1.0"}, {"coreSha256", "other"},
	} {
		if _, e := decodeSettings(bytes.Replace(raw, []byte(bad[0]), []byte(bad[1]), 1)); e == nil {
			t.Error("unsafe controller setting")
		}
	}
}
func TestDisabledController(t *testing.T) {
	s := &fakeStore{frame: []byte("old")}
	call := func(context.Context, settings) ([]byte, error) {
		t.Fatal("disabled controller contacted")
		return nil, invalid
	}
	if poll(context.Background(), s, call, false, time.Second) == nil || s.frame != nil {
		t.Fatal("disabled run retained old data")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()
	s.frame = []byte("old")
	if poll(ctx, s, call, true, time.Millisecond) != nil || s.frame != nil {
		t.Fatal("disabled service must wait and withdraw")
	}
}
