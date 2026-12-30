package projection

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

var (
	errInvalid = errors.New("invalid or incomplete snapshot")
	ErrStale   = errors.New("source marked snapshot stale")
	ErrAuth    = errors.New("controller authorization failed")
	idPattern  = regexp.MustCompile("^[A-Za-z0-9_.:-]{1,128}$")
)

type timestamp int64

func (s *timestamp) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	t := strings.Trim(string(data), `"`)
	if t == "" {
		return nil
	}
	if v, err := strconv.ParseFloat(t, 64); err == nil {
		if v == 0 {
			return nil
		}
		if v >= 1e9 && v < 1e10 {
			v *= 1000
		}
		if !(v >= 1e12 && v < 1e13) {
			return errInvalid
		}
		*s = timestamp(v)
		return nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, t)
	if err != nil {
		return errInvalid
	}
	*s = timestamp(parsed.UnixMilli())
	return nil
}

type metadata struct {
	Updated timestamp `json:"updated"`
	Stale   bool      `json:"stale"`
	Auth    string    `json:"auth"`
}

func SampleTime(name string, data json.RawMessage) (time.Time, bool) {
	switch name {
	case "ips", "ac", "nav", "status", "pve", "nas", "ha", "mihomo":
		var meta metadata
		if json.Unmarshal(data, &meta) == nil && meta.Updated > 0 {
			return time.UnixMilli(int64(meta.Updated)), true
		}
	}
	return time.Time{}, false
}

func decode(data json.RawMessage, dst any) error {
	// Avoid including source text, URLs, or credentials in diagnostic errors.
	if len(data) == 0 || len(data) > 16<<20 || json.Unmarshal(data, dst) != nil {
		return errInvalid
	}
	return nil
}

func safeText(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 256 || strings.Contains(s, "://") || strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return ""
	}
	return s
}
func uniqueAdd(items []string, val string) []string {
	if val != "" && !slices.Contains(items, val) {
		return append(items, val)
	}
	return items
}
func textList(items []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, s := range items {
		if v := safeText(s); v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
func validIP(s string) string {
	ip, err := netip.ParseAddr(s)
	if err != nil || ip.Zone() != "" || ip.IsMulticast() || ip.IsUnspecified() {
		return ""
	}
	return ip.Unmap().String()
}
func macID(s string) string {
	mac, err := net.ParseMAC(strings.TrimSpace(s))
	if err != nil || len(mac) != 6 || mac[0]&1 != 0 || mac.String() == "00:00:00:00:00:00" {
		return ""
	}
	return mac.String()
}

type sources struct {
	site     graph
	ips      addressMap
	ac       wireless
	nav      navigation
	status   health
	pve, nas inventory
	ha       automation
	proxy    Proxy
	proxies  map[string]route
}

func (s *sources) read(name string, data json.RawMessage) error {
	if len(data) > 16<<20 {
		return errInvalid
	}
	switch name {
	case "ips", "ac", "nav", "status", "pve", "nas", "ha":
		var m metadata
		if decode(data, &m) != nil {
			return errInvalid
		}
		if name == "ac" && m.Auth == "denied" {
			return ErrAuth
		}
		if name == "ac" && m.Auth == "expired" {
			return ErrStale
		}
		if m.Stale {
			return ErrStale
		}
		if name != "nav" && name != "status" && m.Updated <= 0 {
			return errInvalid
		}
	}
	switch name {
	case "topology":
		return s.site.read(data)
	case "ips":
		return s.ips.read(data)
	case "ac":
		return s.ac.read(data)
	case "nav":
		return s.nav.read(data)
	case "status":
		return s.status.read(data)
	case "pve":
		return s.pve.read("pve", data)
	case "nas":
		return s.nas.read("nas", data)
	case "ha":
		return s.ha.read(data)
	case "version", "configs", "proxies", "connections":
		return s.readProxy(name, data)
	default:
		return errors.New("unsupported projection")
	}
}

func Validate(name string, data json.RawMessage) error { return new(sources).read(name, data) }

func Build(inputs map[string]json.RawMessage, now time.Time) (View, error) {
	return BuildWithHosts(inputs, now, nil)
}

// BuildWithHosts joins independently validated snapshots. Callers expire sources
// using their individual TTLs before joining. A bad source never poisons another.
func BuildWithHosts(inputs map[string]json.RawMessage, now time.Time, hosts []string) (View, error) {
	s := sources{proxy: Proxy{Groups: []Group{}, Connections: []Connection{}}}
	var errs []error
	for _, name := range []string{"topology", "ips", "ac", "nav", "status", "pve", "nas", "ha", "version", "configs", "proxies", "connections"} {
		data, ok := inputs[name]
		if !ok {
			continue
		}
		if err := s.read(name, data); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	v := View{
		Devices: []Device{}, Nodes: []Node{}, Edges: []Edge{}, APs: []AP{}, Services: []Service{},
		Containers: []Container{}, Volumes: []Volume{}, Rooms: []Room{}, Bluetooth: []Bluetooth{}, Proxy: s.proxy,
	}
	s.devices(&v, now)
	s.infrastructure(&v)
	s.services(&v, hosts)
	s.connections(&v, now.UnixMilli())
	v.mergeGraph(s.site)
	return v, errors.Join(errs...)
}
