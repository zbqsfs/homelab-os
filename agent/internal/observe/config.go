// Package observe implements the household profile. It has no dependency on
// the legacy agent, policy reconciler, hardware controllers, or Docker socket.
package observe

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"homelab-agent/internal/auth"
	"homelab-agent/internal/config"
	"homelab-agent/internal/projection"
	"io"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type Source struct {
	localView  bool
	Origin     string `json:"origin,omitempty"`
	Address    string `json:"address,omitempty"`
	Credential string `json:"credential,omitempty"`
	Interval   int    `json:"interval"`
	TTL        int    `json:"ttl"`
	Timeout    int    `json:"timeout"`
}
type Profile struct {
	manifestOK    func() bool
	Probes        *Probes           `json:"probes,omitempty"`
	Version       int               `json:"version"`
	Mode          string            `json:"mode"`
	Clients       []string          `json:"clients"`
	Sources       map[string]Source `json:"sources"`
	Links         map[string]string `json:"links"`
	ServiceHosts  []string          `json:"serviceHosts"`
	Protected     []string          `json:"protected"`
	RetentionDays int               `json:"retentionDays"`
	Topology      json.RawMessage   `json:"topology,omitempty"`
	Site          config.SiteConfig `json:"-"`
	DataDir       string            `json:"-"`
	hashes        map[string][32]byte
}

var sourceIDs = []string{"wan", "devices", "ips", "nav", "status", "ac", "pve", "nas", "ha", "version", "configs", "proxies", "connections"}
var paths = map[string]string{"ips": "/api/ips", "nav": "/api/nav", "status": "/api/status", "ac": "/v1/ac", "pve": "/v1/pve", "nas": "/v1/nas", "ha": "/v1/ha", "version": "/version", "configs": "/configs", "proxies": "/proxies", "connections": "/connections"}

func mihomo(id string) bool {
	return slices.Contains([]string{"version", "configs", "proxies", "connections"}, id)
}
func strict(data []byte, dst any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(dst) != nil || d.Decode(new(any)) != io.EOF {
		return errors.New("invalid JSON or unsupported field")
	}
	return nil
}
func privateFile(dir, name string) ([]byte, error) {
	path := filepath.Join(dir, name)
	f, err := os.Lstat(path)
	if err != nil || !f.Mode().IsRegular() || f.Mode().Perm()&0077 != 0 || f.Size() > 512<<10 {
		return nil, fmt.Errorf("%s must be a bounded private file (0600)", name)
	}
	return os.ReadFile(path)
}
func checkAuth(b []byte) (*auth.ParsedConfig, error) {
	var a auth.Config
	c, e := auth.ParseConfigBytes(b)
	if e != nil || json.Unmarshal(b, &a) != nil || !a.Enabled || a.ProxySecretHex == "" || len(a.WhitelistMACs)+len(a.WhitelistTailscaleIPs) > 0 {
		return nil, errors.New("password and proxy authentication required, no whitelists")
	}
	return c, nil
}
func Load(dir string) (*Profile, error) {
	p := &Profile{DataDir: dir, hashes: map[string][32]byte{}}
	for _, name := range []string{"site.json", "observe.json"} {
		b, err := privateFile(dir, name)
		if err != nil {
			return nil, err
		}
		if name == "site.json" {
			err = strict(b, &p.Site)
		} else {
			err = strict(b, p)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		p.hashes[name] = sha256.Sum256(b)
	}
	if e := p.validate(); e != nil {
		return nil, e
	}
	return p, nil
}

// A changed profile requires a restart. Revocation must not leave an old
// poller running, even if an operator replaces a file with malformed JSON.
func (p *Profile) unchanged() bool {
	if p.manifestOK != nil && !p.manifestOK() {
		return false
	}
	for file, sum := range p.hashes {
		b, e := privateFile(p.DataDir, file)
		if e != nil || sha256.Sum256(b) != sum {
			return false
		}
	}
	return true
}

var regexpID = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
var hostPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*[a-z0-9]$`)

func cleanURL(s string) bool {
	u, e := url.Parse(s)
	return e == nil && u.Scheme == "https" && hostPattern.MatchString(u.Hostname()) && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && !strings.ContainsAny(s, "\\#@") && u.RawPath == "" && !strings.Contains(u.Path, "..")
}
func allowedLAN(n netip.Prefix) bool {
	// Every member must be private or in the documentation-only test block.
	for _, base := range []netip.Prefix{
		netip.PrefixFrom(netip.AddrFrom4([4]byte{10}), 8),
		netip.PrefixFrom(netip.AddrFrom4([4]byte{172, 16}), 12),
		netip.PrefixFrom(netip.AddrFrom4([4]byte{192, 168}), 16),
		netip.MustParsePrefix("192.0.2.0/24"),
	} {
		if n.Bits() >= base.Bits() && n.Bits() <= 30 && base.Contains(n.Addr()) && n == n.Masked() {
			return true
		}
	}
	return false
}
func usable(n netip.Prefix, addr netip.Addr) bool {
	return addr.Is4() && n.Contains(addr) && addr != n.Addr() && n.Contains(addr.Next())
}
func (p *Profile) validate() error {
	s := &p.Site
	netw, err := netip.ParsePrefix(s.LANSubnet)
	ip, _ := netip.ParseAddr(s.GatewayIP)
	if err != nil || !allowedLAN(netw) || !usable(netw, ip) {
		return errors.New("invalid gateway or LAN")
	}
	if len(s.AllowedHosts) == 0 || len(p.Clients) == 0 || p.Version != 1 || !p.validProbes() || p.RetentionDays < 1 || p.RetentionDays > 90 {
		return errors.New("require v1 observe or explicitly scoped probe mode, explicit hosts and clients, retentionDays 1..90")
	}
	for _, h := range s.AllowedHosts {
		if !hostPattern.MatchString(h) || strings.Contains(h, "..") {
			return errors.New("invalid Host")
		}
	}
	seen := map[string]bool{}
	for _, id := range p.Protected {
		if !regexpID.MatchString(id) || seen[id] {
			return errors.New("invalid or duplicate protected ID")
		}
		seen[id] = true
	}
	seen = map[string]bool{}
	for _, h := range p.Clients {
		if seen[h] {
			return errors.New("duplicate client")
		}
		seen[h] = true
		a, e := netip.ParseAddr(h)
		if e != nil || a == ip || !usable(netw, a) || a.String() != h {
			return errors.New("clients must be explicit LAN addresses")
		}
	}
	m := s.StorageMounts
	if !strings.HasPrefix(m.PrimaryMount, "/mnt/") || filepath.Clean(m.PrimaryMount) != m.PrimaryMount || !strings.HasPrefix(m.RouterDataDir, m.PrimaryMount+"/") || filepath.Clean(m.RouterDataDir) != m.RouterDataDir || !strings.HasPrefix(m.PrimaryBlock, "/dev/") || filepath.Clean(m.PrimaryBlock) != m.PrimaryBlock || strings.ContainsAny(m.RouterDataDir, "?#%\\ \n\t") {
		return errors.New("invalid dedicated volume")
	}
	if len(s.DriveRoots)+len(s.SpeedHosts)+len(s.Autopilot.Hosts)+len(s.Autopilot.Lanes) > 0 || s.EscapeInterface != "" || s.HARecorderDB != "" || s.HAStorage != "" || s.RescuePort != 0 {
		return errors.New("unsupported control or local storage options")
	}
	for id, l := range p.Links {
		if !slices.Contains([]string{"router", "ac", "homeport", "pve", "dsm", "ha", "openclash", "pcc"}, id) || !cleanURL(l) {
			return errors.New("invalid management link")
		}
	}
	for _, h := range p.ServiceHosts {
		if strings.Contains(h, "/") || !cleanURL("https://"+h) {
			return errors.New("invalid service host")
		}
	}
	for id, src := range p.Sources {
		if !slices.Contains(sourceIDs, id) || !validSource(id, src, netw) {
			return errors.New("unsupported source, endpoint, credential reference or polling bounds")
		}
	}
	return p.topology()
}

func validSource(id string, s Source, lan netip.Prefix) bool {
	if s.Interval < 1 || s.Interval > 3600 || s.TTL < s.Interval || s.TTL > 86400 || s.Timeout < 1 || s.Timeout > 10 {
		return false
	}
	if id == "wan" || id == "devices" {
		return s.Origin == "" && s.Address == "" && s.Credential == ""
	}
	if mihomo(id) {
		return s.Origin == "" && s.Address == "" && s.Credential == "MIHOMO_SECRET"
	}
	a, e := netip.ParseAddr(s.Address)
	u, err := url.Parse(s.Origin)
	return e == nil && usable(lan, a) && s.Interval >= 10 && err == nil && cleanURL(s.Origin) && u.Path == "" && (s.Credential == "" || s.Credential == "HL_"+strings.ToUpper(id)+"_TOKEN")
}

func (p *Profile) topology() error {
	var t struct {
		Nodes []map[string]string `json:"nodes"`
		Edges []map[string]string `json:"edges"`
	}
	if len(p.Topology) > 0 && strict(p.Topology, &t) != nil {
		return errors.New("invalid topology")
	}
	for _, sw := range p.Site.Switches {
		t.Nodes = append(t.Nodes, map[string]string{"id": sw.ID, "name": sw.Name, "kind": "bridge", "parentId": sw.UplinkNode})
	}
	for _, ap := range p.Site.APNodes {
		if ap.ID == "" || ap.SSHHost != "" || ap.SSHKeyPath != "" || ap.Source != "" || ap.PasswordFile != "" {
			return errors.New("use only passive AP declarations")
		}
		t.Nodes = append(t.Nodes, map[string]string{"id": "ap:" + ap.ID, "name": ap.Name, "model": ap.Model, "kind": "ap", "parentId": ap.Switch})
	}
	if len(t.Nodes) == 0 && len(t.Edges) == 0 {
		p.Topology = nil
		return nil
	}
	p.Topology, _ = json.Marshal(t)
	return projection.Validate("topology", p.Topology)
}
