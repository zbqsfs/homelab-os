// Package managed implements single-target adapters for the local operator CLI.
// Importing this package does not start a poller or register any HTTP routes.
package managed

import (
	"context"
	"errors"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	ErrInvalid     = errors.New("invalid managed target or transition")
	ErrUnavailable = errors.New("managed state unavailable")
	ErrConflict    = errors.New("managed target changed")
	ErrUncertain   = errors.New("managed write outcome unconfirmed")
)

// Target is an operator-supplied allowlist entry. Credential names are fixed per kind.
type Target struct {
	Kind        string   `json:"kind"`
	ID          string   `json:"id"`
	Host        string   `json:"host,omitempty"`
	Address     string   `json:"address"`
	Port        int      `json:"port"`
	Credential  string   `json:"credential"`
	Node        string   `json:"node,omitempty"`
	NonCritical bool     `json:"nonCritical,omitempty"`
	Choices     []string `json:"choices,omitempty"`
}

var (
	label       = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	entity      = regexp.MustCompile(`^(light|switch)\.[a-z0-9_]{1,96}$`)
	vmid        = regexp.MustCompile(`^[1-9][0-9]{2,8}$`)
	containerID = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

func validHost(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for _, part := range strings.Split(h, ".") {
		if !label.MatchString(part) {
			return false
		}
	}
	return true
}

func validName(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 160 || !utf8.ValidString(s) || strings.TrimSpace(s) != s || strings.ContainsAny(s, "/\\?#%") {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func (t Target) Validate() error {
	if t.Port < 1 || t.Port > 65535 || t.Credential != "HL_MANAGED_"+strings.ToUpper(t.Kind)+"_TOKEN" {
		return ErrInvalid
	}
	if t.Kind == "mihomo" {
		if t.Host != "" || t.Address != "127.0.0.1" || t.Node != "" || t.NonCritical || !validName(t.ID) ||
			slices.Contains([]string{"GLOBAL", "DIRECT", "REJECT", "PASS", "COMPATIBLE"}, strings.ToUpper(t.ID)) || len(t.Choices) < 2 || len(t.Choices) > 64 {
			return ErrInvalid
		}
		seen := map[string]bool{t.ID: true}
		for _, choice := range t.Choices {
			if !validName(choice) || seen[choice] {
				return ErrInvalid
			}
			seen[choice] = true
		}
		return nil
	}
	ip, err := netip.ParseAddr(t.Address)
	if err != nil || !ip.Is4() || (!ip.IsPrivate() && !netip.MustParsePrefix("192.0.2.0/24").Contains(ip)) || !validHost(t.Host) || len(t.Choices) != 0 {
		return ErrInvalid
	}
	if hostIP, err := netip.ParseAddr(t.Host); err == nil && hostIP != ip {
		return ErrInvalid
	}
	switch t.Kind {
	case "ha":
		if !entity.MatchString(t.ID) || strings.HasSuffix(t.ID, ".all") || t.Node != "" || t.NonCritical {
			return ErrInvalid
		}
	case "pve":
		if !vmid.MatchString(t.ID) || !label.MatchString(t.Node) || !t.NonCritical {
			return ErrInvalid
		}
	case "nas":
		if !containerID.MatchString(t.ID) || !t.NonCritical || t.Node != "" || t.Port == 2375 || t.Port == 2376 {
			return ErrInvalid
		}
	default:
		return ErrInvalid
	}
	return nil
}

func (t Target) Allows(after string) bool {
	if t.Validate() != nil {
		return false
	}
	switch t.Kind {
	case "ha":
		return after == "on" || after == "off"
	case "pve", "nas":
		return after == "running" || after == "stopped"
	case "mihomo":
		return slices.Contains(t.Choices, after)
	}
	return false
}

// State returns only a supported reversible value for this exact target.
func (t Target) State(ctx context.Context) (string, error) {
	s, err := t.session()
	if err != nil {
		return "", err
	}
	snap, err := s.read(ctx)
	if err != nil {
		return "", err
	}
	return snap.value, nil
}

// Change never retries a write and never performs an implicit rollback.
// A rollback must itself use Change with the expected values reversed.
func (t Target) Change(ctx context.Context, before, after string) error {
	s, err := t.session()
	if err != nil {
		return err
	}
	return s.change(ctx, before, after)
}

func (s session) change(ctx context.Context, before, after string) error {
	if before == after || !s.Allows(before) || !s.Allows(after) {
		return ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	snap, err := s.read(ctx)
	if err != nil {
		return err
	}
	if snap.value != before {
		return ErrConflict
	}
	if ctx.Err() != nil {
		return ErrUnavailable
	}
	if err := s.write(ctx, snap, after); err != nil {
		if errors.Is(err, ErrConflict) {
			return ErrConflict
		}
		return ErrUncertain
	}
	next, err := s.read(ctx)
	if err != nil || next.value != after || ctx.Err() != nil {
		return ErrUncertain
	}
	return nil
}
