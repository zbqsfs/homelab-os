// Package publisher validates shared data formats and protects local publisher files.
package publisher

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"unicode/utf8"
)

const limit = 4 << 20

var invalid = errors.New("invalid publisher data")

type obj = map[string]any

// Reject duplicates before projection. Decoding into map[string]any alone would
// allow a later key to shadow an earlier one. Bound depth and allocation count.
func Parse(raw []byte) (obj, error) {
	if len(raw) == 0 || len(raw) > limit || !utf8.Valid(raw) {
		return nil, invalid
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	budget := 400000
	var read func(int) (any, error)
	read = func(depth int) (any, error) {
		budget--
		t, e := d.Token()
		if depth > 24 || budget < 0 || e != nil {
			return nil, invalid
		}
		switch t {
		case json.Delim('{'):
			o := obj{}
			for d.More() {
				token, e := d.Token()
				key, ok := token.(string)
				if !ok || e != nil {
					return nil, invalid
				}
				if _, dup := o[key]; dup {
					return nil, invalid
				}
				o[key], e = read(depth + 1)
				if e != nil {
					return nil, invalid
				}
			}
			end, e := d.Token()
			if end != json.Delim('}') || e != nil {
				return nil, invalid
			}
			return o, nil
		case json.Delim('['):
			a := []any{}
			for d.More() {
				item, e := read(depth + 1)
				if e != nil {
					return nil, invalid
				}
				a = append(a, item)
			}
			end, e := d.Token()
			if end != json.Delim(']') || e != nil {
				return nil, invalid
			}
			return a, nil
		default:
			return t, nil
		}
	}
	v, e := read(0)
	root, ok := v.(obj)
	if _, tail := d.Token(); e != nil || !ok || tail != io.EOF {
		return nil, invalid
	}
	return root, nil
}

func supported(id string) bool {
	switch id {
	case "ips", "ac", "nav", "status", "pve", "nas", "mihomo":
		return true
	}
	return false
}

// Manifest checks a single key against its host, rejects aliases and forbids key reuse.
func Manifest(conf []byte, machine, id string, expected ed25519.PublicKey) error {
	host, err := hex.DecodeString(machine)
	if !supported(id) || err != nil || len(host) != 32 || [32]byte(host) == [32]byte{} || hex.EncodeToString(host) != machine || len(expected) != ed25519.PublicKeySize {
		return invalid
	}
	c, e := Parse(conf)
	if e != nil || c["version"] != json.Number("1") || c["machine"] != machine {
		return invalid
	}
	for k, v := range c {
		switch k {
		case "version", "machine", "keys":
		case "devices":
			if _, ok := v.(bool); !ok {
				return invalid
			}
		default:
			return invalid
		}
	}
	keys, ok := c["keys"].(obj)
	if !ok || keys[id] != hex.EncodeToString(expected) {
		return invalid
	}
	seen := map[string]bool{}
	for k, v := range keys {
		pub, ok := v.(string)
		blob, e := hex.DecodeString(pub)
		if (!supported(k) && k != "ha") || !ok || e != nil || len(blob) != 32 || pub != hex.EncodeToString(blob) || [32]byte(blob) == [32]byte{} || seen[pub] {
			return invalid
		}
		seen[pub] = true
	}

	return nil
}
