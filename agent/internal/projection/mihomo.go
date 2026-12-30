package projection

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
)

type route struct {
	Type    string
	Now     string
	All     []string
	Alive   *bool
	History []struct{ Delay int }
}

func (s *sources) readProxy(name string, raw json.RawMessage) error {
	switch name {
	case "version":
		var v struct{ Version string }
		if decode(raw, &v) != nil || safeText(v.Version) == "" {
			return errInvalid
		}
		s.proxy.Version = safeText(v.Version)
	case "configs":
		var c struct{ Mode string }
		if decode(raw, &c) != nil || !slices.Contains([]string{"rule", "direct", "global", "script"}, strings.ToLower(c.Mode)) {
			return errInvalid
		}
		s.proxy.Mode = strings.ToLower(c.Mode)
	case "proxies":
		var x struct{ Proxies map[string]route }
		if decode(raw, &x) != nil || x.Proxies == nil || len(x.Proxies) > 20000 {
			return errInvalid
		}
		s.proxies = x.Proxies
		s.proxy.Groups = groups(x.Proxies)
	case "connections":
		var x struct {
			UploadTotal, DownloadTotal *uint64
			Connections                []struct {
				ID               string
				Metadata         struct{ SourceIP, Network string }
				Chains           []string
				Start            timestamp
				Upload, Download *uint64
			}
		}
		if decode(raw, &x) != nil || x.Connections == nil || len(x.Connections) > 65536 {
			return errInvalid
		}
		records := make([]Connection, 0, len(x.Connections))
		seen := map[string]bool{}
		for _, row := range x.Connections {
			if row.ID == "" || seen[row.ID] || row.Upload == nil || row.Download == nil || len(row.Chains) > 64 {
				return errInvalid
			}
			seen[row.ID] = true
			digest := sha256.Sum256([]byte(row.ID))
			c := Connection{
				ID: hex.EncodeToString(digest[:16]), SourceIP: validIP(row.Metadata.SourceIP),
				Network: safeText(row.Metadata.Network), Chain: []string{}, Upload: *row.Upload, Download: *row.Download,
				Kind: "unknown", start: int64(row.Start),
			}
			// Keep chain order and repeats. A missing first hop must never turn the
			// next group into the observed egress.
			for _, name := range row.Chains {
				if safeText(name) == "" {
					c.Chain = []string{}
					break
				}
				c.Chain = append(c.Chain, name)
			}
			records = append(records, c)
		}
		s.proxy.Connections = records
		s.proxy.UploadTotal = x.UploadTotal
		s.proxy.DownloadTotal = x.DownloadTotal
	}
	return nil
}

func groups(routes map[string]route) []Group {
	order := []string{}
	validNext := make(map[string]bool, len(routes))
	for name, r := range routes {
		validNext[name] = r.Now != "" && slices.Contains(r.All, r.Now)
		if r.All != nil && name != "GLOBAL" && safeText(name) != "" {
			order = append(order, name)
		}
	}
	slices.Sort(order)
	if top, ok := routes["GLOBAL"]; ok {
		order = append(append([]string{"GLOBAL"}, top.All...), order...)
	}
	out := []Group{}
	for _, name := range textList(order) {
		if r, ok := routes[name]; !ok || r.All == nil {
			continue
		}
		g := Group{Name: name, Type: safeText(routes[name].Type), Selected: safeText(routes[name].Now),
			Options: textList(routes[name].All), Chain: []string{}, Status: "unknown"}
		seen := map[string]bool{}
		next := name
		for len(g.Chain) < 32 {
			if seen[next] {
				g.Status = "cycle"
				break
			}
			seen[next] = true
			g.Chain = append(g.Chain, next)
			r, ok := routes[next]
			if !ok {
				g.Status = "missing"
				break
			}
			if r.All == nil {
				if r.Alive != nil {
					if *r.Alive {
						g.Status = "online"
					} else {
						g.Status = "offline"
					}
				}
				if n := len(r.History); n > 0 && r.History[n-1].Delay > 0 {
					g.DelayMS = &r.History[n-1].Delay
				}
				break
			}
			next = safeText(r.Now)
			if next == "" {
				break
			}
			if !validNext[g.Chain[len(g.Chain)-1]] {
				g.Status = "missing"
				break
			}
		}
		out = append(out, g)
	}
	return out
}

func (s *sources) classify(chain []string) string {
	if len(chain) == 0 {
		return "unknown"
	}
	leaf := s.proxies[chain[0]]
	if leaf.All != nil {
		return "unknown"
	}
	switch strings.ToUpper(cmp.Or(leaf.Type, chain[0])) {
	case "DIRECT":
		return "direct"
	case "REJECT", "REJECT-DROP", "REJECTDROP":
		return "reject"
	case "PASS", "COMPATIBLE", "SELECTOR", "URLTEST", "FALLBACK", "LOADBALANCE", "RELAY":
		return "unknown"
	}
	if leaf.Type != "" {
		return "proxy"
	}
	return "unknown"
}

func (s *sources) connections(v *View, nowMS int64) {
	type owner struct {
		id    string
		since int64
	}
	owners := map[string]owner{}
	for _, d := range v.Devices {
		if d.Conflict || d.Status != "online" || d.LastSeen > nowMS {
			continue
		}
		for _, a := range d.AddressHistory {
			if !a.eligible(nowMS) || a.Since == 0 || a.Since > int64(s.ips.Updated) || int64(s.ips.Updated) > nowMS {
				continue
			}
			owners[a.IP] = owner{d.ID, a.Since}
		}
	}
	for i := range v.Proxy.Connections {
		c := &v.Proxy.Connections[i]
		c.Kind = s.classify(c.Chain)
		// Avoid assigning an old flow after lease reuse. Both timestamps and a
		// fresh positive identity are mandatory; an IP alone is insufficient.
		if o := owners[c.SourceIP]; o.id != "" && c.start >= o.since && c.start <= nowMS {
			c.DeviceID, c.OwnerBasis = o.id, "since"
		}
	}
}
