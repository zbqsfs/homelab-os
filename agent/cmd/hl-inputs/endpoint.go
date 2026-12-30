package main

import (
	"encoding/json"
	"net/netip"
	"strconv"
	"strings"
)

type endpoint struct {
	trust, host, address, port string
}

type settings struct {
	interval int
	groups   map[string]endpoint
}

// host selects TLS and HTTP identity only. Connections always dial a fixed
// literal IPv4 address directly. Never interpret a URL, path or proxy.
func validHost(host, address string) bool {
	if host == address {
		return true
	}
	if host == "" || len(host) > 253 || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return false
	}
	if _, e := netip.ParseAddr(host); e == nil {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, ch := range label {
			if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-') {
				return false
			}
		}
	}
	final := host[strings.LastIndexByte(host, '.')+1:]
	return strings.IndexFunc(final, func(ch rune) bool { return ch >= 'a' && ch <= 'z' }) >= 0
}

func decodeSettings(raw []byte) (settings, error) {
	return parseSettings(raw, netip.Addr.IsPrivate)
}

func parseSettings(raw []byte, allowed func(netip.Addr) bool) (settings, error) {
	var s settings
	c, e := parse(raw)
	if len(raw) > 1024 || e != nil || len(c) != 5 || c["version"] != json.Number("1") {
		return settings{}, invalid
	}
	n, ok := c["interval"].(json.Number)
	interval, e := n.Int64()
	if !ok || e != nil || interval < 15 || interval > 60 {
		return settings{}, invalid
	}
	s.interval = int(interval)
	s.groups = map[string]endpoint{}
	for _, name := range []string{"home", "pve", "nas"} {
		if c[name] == "off" {
			continue
		}
		v, ok := c[name].(obj)
		if !ok || len(v) != 4 {
			return settings{}, invalid
		}
		trust, _ := v["trust"].(string)
		if trust != "private" && (name != "home" || trust != "system") {
			return settings{}, invalid
		}
		address, _ := v["address"].(string)
		ip, e := netip.ParseAddr(address)
		if e != nil || !ip.Is4() || ip.String() != address || !allowed(ip) {
			return settings{}, invalid
		}
		host, _ := v["host"].(string)
		if !validHost(host, address) {
			return settings{}, invalid
		}
		num, ok := v["port"].(json.Number)
		port, e := num.Int64()
		if !ok || e != nil || port < 1 || port > 65535 {
			return settings{}, invalid
		}
		ep := endpoint{trust: trust, host: host, address: address, port: strconv.FormatInt(port, 10)}
		for _, other := range s.groups {
			if other.address == ep.address && other.port == ep.port {
				return settings{}, invalid
			}
		}
		s.groups[name] = ep
	}
	return s, nil
}
