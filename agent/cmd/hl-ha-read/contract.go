package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/netip"
	"reflect"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"homelab-agent/internal/projection"
)

const maxPayload = 64 << 10
const lifetime = 150 * time.Second
const domain = "homelab-projection-v1\x00ha\x00"

var refused = errors.New("HA reader not ready")
var temporary = errors.New("HA service unavailable")

type endpoint struct {
	Version  int    `json:"version"`
	Enabled  bool   `json:"enabled"`
	Interval int    `json:"interval"`
	Host     string `json:"host,omitempty"`
	Address  string `json:"address,omitempty"`
	Port     int    `json:"port,omitempty"`
	Leaf     string `json:"leafSHA256,omitempty"`
}

func hash(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func digest(s string) bool {
	h, err := hex.DecodeString(s)
	return err == nil && len(h) == sha256.Size && hex.EncodeToString(h) == s && s != strings.Repeat("0", 64)
}

var label = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func (e endpoint) active() bool {
	ip, err := netip.ParseAddr(e.Address)
	if err != nil || !ip.Is4() || !ip.IsPrivate() || ip.String() != e.Address ||
		!e.Enabled || e.Version != 1 || e.Interval < 15 || e.Interval > 60 || e.Port < 1 || e.Port > 65535 ||
		!digest(e.Leaf) || len(e.Host) > 253 || !strings.Contains(e.Host, ".") {
		return false
	}
	if _, err := netip.ParseAddr(e.Host); err == nil {
		return false
	}
	for _, part := range strings.Split(e.Host, ".") {
		if !label.MatchString(part) {
			return false
		}
	}
	return true
}

// Reject duplicates before decoding. Comparing the resulting JSON value with
// the typed round trip also rejects case aliases, extra nulls and missing fields.
func unique(d *json.Decoder, depth int) bool {
	if depth > 6 {
		return false
	}
	token, err := d.Token()
	if err != nil || token == nil {
		return false
	}
	open, ok := token.(json.Delim)
	if !ok {
		return true
	}
	if open != '{' && open != '[' {
		return false
	}
	seen := make(map[string]bool)
	for d.More() {
		if open == '{' {
			key, err := d.Token()
			s, ok := key.(string)
			if err != nil || !ok || seen[s] {
				return false
			}
			seen[s] = true
		}
		if !unique(d, depth+1) {
			return false
		}
	}
	_, err = d.Token()
	return err == nil
}

func exact(raw []byte, dst any) bool {
	if len(raw) > maxPayload || !utf8.Valid(raw) || !unique(json.NewDecoder(bytes.NewReader(raw)), 0) || json.Unmarshal(raw, dst) != nil {
		return false
	}
	encoded, err := json.Marshal(dst)
	var actual, typed any
	return err == nil && json.Unmarshal(raw, &actual) == nil && json.Unmarshal(encoded, &typed) == nil && reflect.DeepEqual(actual, typed)
}

type report struct {
	Version   int                    `json:"version"`
	Updated   int64                  `json:"updated"`
	Rooms     []projection.Room      `json:"rooms"`
	Bluetooth []projection.Bluetooth `json:"bluetooth"`
}

func named(name, status string) bool {
	switch status {
	case "available", "unknown", "unavailable", "no_update":
	default:
		return false
	}
	return name != "" && strings.TrimSpace(name) == name && len(name) <= 128 && utf8.RuneCountInString(name) <= 64 &&
		strings.IndexFunc(name, func(r rune) bool { return !unicode.IsPrint(r) || r == utf8.RuneError }) < 0
}

func decodeReport(raw []byte, now time.Time) ([]byte, error) {
	var data report
	if !exact(raw, &data) || data.Version != 1 || len(data.Rooms) < 1 || len(data.Rooms) > 64 || data.Bluetooth == nil || len(data.Bluetooth) > 64 ||
		data.Updated <= 0 || data.Updated > now.Unix() || now.Sub(time.Unix(data.Updated, 0)) >= lifetime {
		return nil, refused
	}
	for _, r := range data.Rooms {
		live := r.Status == "available"
		if !named(r.Name, r.Status) || live != (r.Lux != nil || r.Presence != nil) || live != (r.UpdatedAt != 0) ||
			r.UpdatedAt < 0 || r.UpdatedAt > data.Updated || r.Lux != nil && *r.Lux > 1e8 {
			return nil, refused
		}
	}
	for _, b := range data.Bluetooth {
		if !named(b.Name, b.Status) || b.MAC != "" || b.RoomID == "" || b.Source != "BTHome" || (b.Status == "available") != (b.Battery != nil) {
			return nil, refused
		}
	}
	clean, err := json.Marshal(data)
	if err != nil || len(clean) > maxPayload || projection.Validate("ha", clean) != nil {
		return nil, refused
	}
	return clean, nil
}

func newTicket(random []byte) string { return "hlor1_" + base64.RawURLEncoding.EncodeToString(random) }
func ticketOK(s string) bool {
	if len(s) != 49 {
		return false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(s[6:])
	return err == nil && len(b) == 32 && !bytes.Equal(b, make([]byte, 32)) && newTicket(b) == s
}

type identity struct {
	server  endpoint
	token   string
	roots   string
	key     [ed25519.SeedSize]byte
	binding string
}

func (id *identity) public() ed25519.PublicKey {
	key := ed25519.NewKeyFromSeed(id.key[:])
	defer clear(key)
	return key.Public().(ed25519.PublicKey)
}

func (id *identity) sign(b []byte) []byte {
	key := ed25519.NewKeyFromSeed(id.key[:])
	defer clear(key)
	sig := ed25519.Sign(key, append([]byte(domain), b...))
	return append(sig, b...)
}

func verify(b []byte, pub ed25519.PublicKey) bool {
	return len(pub) == ed25519.PublicKeySize && len(b) > ed25519.SignatureSize && len(b) <= ed25519.SignatureSize+maxPayload &&
		ed25519.Verify(pub, append([]byte(domain), b[ed25519.SignatureSize:]...), b[:ed25519.SignatureSize])
}

func paired(raw []byte, machine string, key ed25519.PublicKey) bool {
	var m struct {
		Version int               `json:"version"`
		Machine string            `json:"machine"`
		Devices bool              `json:"devices"`
		Keys    map[string]string `json:"keys"`
	}
	if !exact(raw, &m) || m.Version != 1 || !digest(machine) || m.Machine != machine || m.Keys["ha"] != hex.EncodeToString(key) {
		return false
	}
	seen := map[string]bool{}
	for k, v := range m.Keys {
		switch k {
		case "ips", "ac", "nav", "status", "pve", "nas", "ha", "mihomo":
		default:
			return false
		}
		if !digest(v) || seen[v] {
			return false
		}
		seen[v] = true
	}
	return true
}
