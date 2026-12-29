// Package brief serves a single validated, immutable observation summary.
// It has no agent integration, file selection, commands or network transport.
package brief

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"slices"
	"strconv"
	"unicode/utf8"
)

const maxExport = 256 << 10

var invalid = errors.New("invalid household summary")
var sourceNames = []string{"wan", "devices", "ips", "nav", "status", "ac", "pve", "nas", "ha", "version", "configs", "proxies", "connections"}
var statuses = []string{"ok", "denied", "unavailable", "pending", "paused", "stale", "unconfigured"}

// Decode fields explicitly to reject duplicate keys and case-insensitive aliases.
type object map[string]json.RawMessage

func fields(raw []byte, allowed ...string) (object, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return nil, invalid
	}
	out := object{}
	for dec.More() {
		k, err := dec.Token()
		name, ok := k.(string)
		if err != nil || !ok || out[name] != nil || !slices.Contains(allowed, name) {
			return nil, invalid
		}
		var v json.RawMessage
		if dec.Decode(&v) != nil {
			return nil, invalid
		}
		out[name] = v
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') || dec.Decode(new(any)) != io.EOF {
		return nil, invalid
	}
	return out, nil
}

type summary struct {
	Devices     uint64            `json:"devices"`
	Services    uint64            `json:"services"`
	Sources     map[string]string `json:"sources"`
	HourBuckets int               `json:"hourBuckets"`
	Upload      *uint64           `json:"uploadBytes"`
	Download    *uint64           `json:"downloadBytes"`
}

func unsigned(raw json.RawMessage) (uint64, error) {
	return strconv.ParseUint(string(raw), 10, 64)
}

func load(r io.Reader) (summary, error) {
	var s summary
	raw, err := io.ReadAll(io.LimitReader(r, maxExport+1))
	if err != nil || len(raw) > maxExport || !utf8.Valid(raw) {
		return s, invalid
	}
	top, err := fields(raw, "sources", "hours", "devices", "services")
	if err != nil || len(top) != 4 {
		return s, invalid
	}
	if s.Devices, err = unsigned(top["devices"]); err != nil || s.Devices > 1000000 {
		return s, invalid
	}
	if s.Services, err = unsigned(top["services"]); err != nil || s.Services > 1000000 {
		return s, invalid
	}
	sources, err := fields(top["sources"], sourceNames...)
	if err != nil || len(sources) != len(sourceNames) {
		return s, invalid
	}
	s.Sources = map[string]string{}
	for k, v := range sources {
		var state string
		if json.Unmarshal(v, &state) != nil || !slices.Contains(statuses, state) {
			return s, invalid
		}
		s.Sources[k] = state
	}
	var hours []json.RawMessage
	if json.Unmarshal(top["hours"], &hours) != nil || hours == nil || len(hours) > 90*24+1 {
		return s, invalid
	}
	var prev, up, down uint64
	for _, row := range hours {
		h, err := fields(row, "time", "upload", "download")
		if err != nil {
			return s, invalid
		}
		ms, e1 := unsigned(h["time"])
		u, e2 := unsigned(h["upload"])
		d, e3 := unsigned(h["download"])
		if e1 != nil || e2 != nil || e3 != nil || ms <= prev || ms > 253402300799999 || ms%3600000 != 0 || u > math.MaxUint64-up || d > math.MaxUint64-down {
			return s, invalid
		}
		prev, up, down = ms, up+u, down+d
	}
	s.HourBuckets = len(hours)
	if len(hours) > 0 {
		s.Upload = &up
		s.Download = &down
	}
	return s, nil
}
