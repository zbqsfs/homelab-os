// hl-mihomo-read issues four read-only requests on the loopback interface.
// It never writes to the controller or exposes an HTTP or IPC endpoint.
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	contextTag = "homelab-projection-v1\x00mihomo\x00"
	limit      = 4 << 20
	interval   = 2 * time.Second
	deadline   = 1800 * time.Millisecond
)

var invalid = errors.New("refused")

type credentials struct {
	seed, generation [32]byte
	controller       settings
}

func (c credentials) public() ed25519.PublicKey {
	key := ed25519.NewKeyFromSeed(c.seed[:])
	defer clear(key)
	return key.Public().(ed25519.PublicKey)
}
func (c credentials) sign(body []byte) []byte {
	key := ed25519.NewKeyFromSeed(c.seed[:])
	defer clear(key)
	return append(ed25519.Sign(key, append([]byte(contextTag), body...)), body...)
}

type history struct {
	Delay *uint32 `json:"delay"`
}
type route struct {
	Type    string    `json:"type"`
	Now     string    `json:"now,omitempty"`
	All     *[]string `json:"all,omitempty"`
	Alive   *bool     `json:"alive,omitempty"`
	History []history `json:"history,omitempty"`
}
type flow struct {
	ID       string `json:"id"`
	Metadata struct {
		SourceIP string `json:"sourceIP"`
		Network  string `json:"network"`
	} `json:"metadata"`
	Chains   []string `json:"chains"`
	Start    string   `json:"start,omitempty"`
	Upload   *uint64  `json:"upload"`
	Download *uint64  `json:"download"`
}
type projectionV1 struct {
	Updated int64 `json:"updated"`
	Version struct {
		Version string `json:"version"`
	} `json:"version"`
	Configs struct {
		Mode string `json:"mode"`
	} `json:"configs"`
	Proxies struct {
		Proxies map[string]route `json:"proxies"`
	} `json:"proxies"`
	Connections struct {
		UploadTotal   *uint64 `json:"uploadTotal"`
		DownloadTotal *uint64 `json:"downloadTotal"`
		Connections   []flow  `json:"connections"`
	} `json:"connections"`
}

// Refuse repeated keys and case aliases before decoding a typed projection.
// Only names inside the proxies map are case sensitive.
func walk(d *json.Decoder, depth int, labels bool) bool {
	if depth > 32 {
		return false
	}
	tok, e := d.Token()
	if e != nil {
		return false
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return depth > 0
	}
	if delim != '{' && (delim != '[' || depth == 0) {
		return false
	}
	seen := map[string]bool{}
	for d.More() {
		names := false
		if delim == '{' {
			raw, e := d.Token()
			key, ok := raw.(string)
			if e != nil || !ok {
				return false
			}
			if !labels {
				key = strings.ToLower(key)
			}
			names = depth == 0 && key == "proxies"
			if seen[key] {
				return false
			}
			seen[key] = true
		}
		if !walk(d, depth+1, names) {
			return false
		}
	}
	_, e = d.Token()
	return e == nil
}
func uniqueObject(data []byte) bool {
	if len(data) > limit || !utf8.Valid(data) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if !walk(d, 0, false) {
		return false
	}
	_, e := d.Token()
	return e == io.EOF
}
func safe(v string) bool {
	if len(v) == 0 || len(v) > 256 || strings.TrimSpace(v) != v {
		return false
	}
	lower := strings.ToLower(v)
	for _, marker := range []string{"://", "bearer ", "private key", "hli1_", "token=", "password=", "secret=", "authorization:"} {
		if strings.Contains(lower, marker) {
			return false
		}
	}
	return !strings.ContainsRune(v, utf8.RuneError) && strings.IndexFunc(v, unicode.IsControl) < 0
}

// The pinned Mihomo core encodes a no-flow state as a literal null. An
// omitted key, missing totals, duplicate keys or a malformed array remain
// invalid. Normalize only this exact representation to an empty list.
func (p *projectionV1) normalizeEmpty(data []byte) bool {
	if p.Connections.Connections != nil {
		return true
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || string(fields["connections"]) != "null" || p.Connections.UploadTotal == nil || p.Connections.DownloadTotal == nil {
		return false
	}
	p.Connections.Connections = []flow{}
	return true
}
func (p *projectionV1) validate() bool {
	if !safe(p.Version.Version) {
		return false
	}
	p.Configs.Mode = strings.ToLower(p.Configs.Mode)
	switch p.Configs.Mode {
	case "rule", "global", "direct", "script":
	default:
		return false
	}
	if len(p.Proxies.Proxies) == 0 || len(p.Proxies.Proxies) > 20000 {
		return false
	}
	for k, r := range p.Proxies.Proxies {
		if !safe(k) || !safe(r.Type) || r.Now != "" && !safe(r.Now) {
			return false
		}
		if r.All != nil {
			if len(*r.All) > 20000 {
				return false
			}
			for _, v := range *r.All {
				if !safe(v) {
					return false
				}
			}
		}
		if n := len(r.History); n > 0 {
			if r.History[n-1].Delay == nil {
				return false
			}
			r.History = r.History[n-1:]
			p.Proxies.Proxies[k] = r
		}
	}
	c := &p.Connections
	if c.UploadTotal == nil || c.DownloadTotal == nil || c.Connections == nil || len(c.Connections) > 65536 {
		return false
	}
	seen := map[string]bool{}
	for i := range c.Connections {
		f := &c.Connections[i]
		if !safe(f.ID) || seen[f.ID] || f.Upload == nil || f.Download == nil || len(f.Chains) > 64 {
			return false
		}
		seen[f.ID] = true
		sum := sha256.Sum256([]byte(f.ID))
		f.ID = hex.EncodeToString(sum[:16])
		if f.Metadata.SourceIP != "" {
			ip, e := netip.ParseAddr(f.Metadata.SourceIP)
			if e != nil || ip.Zone() != "" {
				return false
			}
			f.Metadata.SourceIP = ip.Unmap().String()
		}
		f.Metadata.Network = strings.ToLower(f.Metadata.Network)
		switch f.Metadata.Network {
		case "tcp", "udp", "icmp", "icmp6", "icmpv6", "":
		default:
			return false
		}
		if f.Start != "" {
			when, e := time.Parse(time.RFC3339Nano, f.Start)
			if e != nil || when.UnixMilli() <= 0 {
				return false
			}
			f.Start = when.UTC().Format(time.RFC3339Nano)
		}
		if f.Chains == nil {
			f.Chains = []string{}
		}
		for _, v := range f.Chains {
			if !safe(v) {
				return false
			}
		}
	}
	return true
}

type getter func(string) ([]byte, error)

func project(at int64, get getter, secret []byte) ([]byte, error) {
	var p projectionV1
	p.Updated = at
	if at <= 0 || len(secret) == 0 {
		return nil, invalid
	}
	for _, x := range []struct {
		path string
		dst  any
	}{{"version", &p.Version}, {"configs", &p.Configs}, {"proxies", &p.Proxies}, {"connections", &p.Connections}} {
		b, e := get(x.path)
		ok := e == nil && uniqueObject(b) && json.Unmarshal(b, x.dst) == nil && (x.path != "connections" || p.normalizeEmpty(b))
		clear(b)
		if !ok {
			return nil, invalid
		}
	}
	if !p.validate() {
		return nil, invalid
	}
	body, e := json.Marshal(p)
	if e != nil || len(body) > limit {
		return nil, invalid
	}
	// Filter even a credential echoed into an otherwise permitted label.
	raw, e := json.Marshal(string(secret))
	if e != nil || len(raw) < 3 || bytes.Contains(body, raw[1:len(raw)-1]) {
		return nil, invalid
	}
	return body, nil
}

type storage interface {
	read() (credentials, error)
	public() (ed25519.PublicKey, error)
	publish(credentials, []byte) error
	withdraw(ed25519.PublicKey) error
}

func poll(ctx context.Context, s storage, fetch func(context.Context, settings) ([]byte, error), repeat bool, every time.Duration) (err error) {
	key, e := s.public()
	if e != nil {
		return invalid
	}
	defer func() {
		if (repeat || err != nil) && s.withdraw(key) != nil {
			err = invalid
		}
	}()
	id, e := s.read()
	if e != nil || !id.public().Equal(key) {
		return invalid
	}
	defer clear(id.seed[:])
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return nil
		}
		if next, e := s.read(); e != nil || next != id {
			return invalid
		}
		child, stop := context.WithTimeout(ctx, deadline)
		var b []byte
		e := invalid
		if id.controller.port != 0 {
			b, e = fetch(child, id.controller)
		}
		timedOut := child.Err() != nil
		stop()
		if ctx.Err() != nil {
			return nil
		}
		if e == nil && !timedOut {
			if s.publish(id, id.sign(b)) != nil {
				return invalid
			}
			if !repeat {
				return nil
			}
		} else if !repeat || s.withdraw(key) != nil {
			return invalid
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}
