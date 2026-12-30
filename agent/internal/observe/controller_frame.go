package observe

import (
	"bytes"
	"encoding/json"
	"io"
	"time"

	"homelab-agent/internal/projection"
)

var controllerParts = [...]string{"version", "configs", "proxies", "connections"}

// A signed read must describe a single point in time. Decode each top-level
// field once, with exact names. The legacy direct controller API is unchanged.
func controllerFrame(raw json.RawMessage) (time.Time, map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	fields := make(map[string]json.RawMessage, len(controllerParts))
	var stamp int64
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return time.Time{}, nil, invalid
	}
	for d.More() {
		k, err := d.Token()
		id, ok := k.(string)
		if err != nil || !ok {
			return time.Time{}, nil, invalid
		}
		if id == "updated" {
			if stamp != 0 || d.Decode(&stamp) != nil || stamp < 1e12 || stamp >= 1e13 {
				return time.Time{}, nil, invalid
			}
			continue
		}
		var part json.RawMessage
		if !mihomo(id) || fields[id] != nil || d.Decode(&part) != nil || len(part) == 0 || part[0] != '{' {
			return time.Time{}, nil, invalid
		}
		fields[id] = part
	}
	if t, err := d.Token(); err != nil || t != json.Delim('}') || d.Decode(new(any)) != io.EOF || stamp == 0 || len(fields) != len(controllerParts) {
		return time.Time{}, nil, invalid
	}
	return time.UnixMilli(stamp), fields, nil
}

// Called under the engine lock. Never join a new route table to old flows.
// Rereading an unchanged file is harmless and cannot extend its lifetime.
func (e *engine) acceptResult(r result) {
	src := e.profile.Sources[r.id]
	if r.id != "version" || !src.localView {
		e.entries[r.id].accept(src, r.raw, r.err, r.now)
		return
	}
	var pending [len(controllerParts)]entry
	if r.err == nil {
		at, parts, err := controllerFrame(r.raw)
		r.err = err
		if err == nil {
			for i, id := range controllerParts {
				x := *e.entries[id]
				if at.After(r.now) || (x.SampledAt == at.UnixMilli() && (x.Status != "ok" || !bytes.Equal(x.raw, parts[id]))) {
					r.err = projection.ErrStale
					break
				}
				x.acceptAt(src, parts[id], nil, r.now, at)
				if x.Status != "ok" {
					r.err = invalid
					if x.Status == "stale" {
						r.err = projection.ErrStale
					}
					break
				}
				pending[i] = x
			}
		}
	}
	for i, id := range controllerParts {
		if r.err != nil {
			e.entries[id].acceptAt(src, nil, r.err, r.now, r.now)
		} else {
			*e.entries[id] = pending[i]
		}
	}
}
