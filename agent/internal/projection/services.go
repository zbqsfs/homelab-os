package projection

import (
	"cmp"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
)

type navEntry struct {
	ID, Name, Group, URL, HostID string
	Category                     string
	LANURL                       string `json:"url_lan"`
	ContainerIDs                 []string
	Visible                      *bool
	Disabled                     bool
	DisplayOnly                  bool `json:"display_only"`
}

type navigation struct {
	Services []navEntry
	Groups   []struct{ ID, Name, Title string }
}

func (n *navigation) read(data json.RawMessage) error {
	var x navigation
	if decode(data, &x) != nil || x.Services == nil {
		return errInvalid
	}
	ids := uniqueIDs{}
	for _, item := range x.Services {
		if !ids.add(item.ID) {
			return errInvalid
		}
		if item.HostID != "" && (!idPattern.MatchString(item.HostID) || !slices.Contains([]string{"vm", "vmm", "pve", "nas", "device"}, strings.Split(item.HostID, ":")[0])) {
			return errInvalid
		}
		if len(item.ContainerIDs) > 64 {
			return errInvalid
		}
		for _, v := range item.ContainerIDs {
			if !idPattern.MatchString(v) {
				return errInvalid
			}
		}
	}
	*n = x
	return nil
}

type check struct {
	ID, Status       string
	LastCheck        timestamp `json:"last_check_ts"`
	Disabled, Paused bool
	DisplayOnly      bool `json:"display_only"`
}
type health map[string]check

func (h *health) read(data json.RawMessage) error {
	var x struct{ Services []check }
	if decode(data, &x) != nil || x.Services == nil {
		return errInvalid
	}
	ids := uniqueIDs{}
	result := health{}
	for _, row := range x.Services {
		if !ids.add(row.ID) {
			return errInvalid
		}
		result[row.ID] = row
	}
	*h = result
	return nil
}

// Navigation supplies display data, never probe targets. Match a trusted
// authority including the port and permit only a simple HTTPS landing page.
func serviceURL(raw string, hosts []string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Opaque != "" || u.Fragment != "" ||
		u.RawQuery != "" || u.ForceQuery || u.RawPath != "" || len(raw) > 256 || !slices.ContainsFunc(hosts, func(h string) bool { return strings.EqualFold(h, u.Host) }) {
		return ""
	}
	if u.Path != "" && u.Path != "/" && u.Path != "/ui" && u.Path != "/ui/" && u.Path != "/nav" {
		return ""
	}
	return u.String()
}

func (s *sources) services(v *View, hosts []string) {
	groups := map[string]string{}
	for _, g := range s.nav.Groups {
		if idPattern.MatchString(g.ID) {
			groups[g.ID] = safeText(cmp.Or(g.Name, g.Title))
		}
	}
	containers := map[string]string{}
	for _, c := range v.Containers {
		containers[c.ID] = c.HostID
	}
	for _, n := range s.nav.Services {
		checked := s.status[n.ID]
		if n.Disabled || n.Visible != nil && !*n.Visible || checked.Disabled {
			continue
		}
		// Homeport also uses category -> groups[].id and groups[].title.
		// Preserve canonical fields when both shapes are present.
		group := cmp.Or(n.Group, n.Category)
		item := Service{
			ID: "service:" + n.ID, Name: cmp.Or(safeText(n.Name), n.ID),
			Status: normalizeState(checked.Status), CheckedAt: int64(checked.LastCheck),
			Group: cmp.Or(groups[group], safeText(group)), HostID: n.HostID, ContainerIDs: []string{},
		}
		if checked.Paused {
			item.Status = "paused"
		}
		if !n.DisplayOnly && !checked.DisplayOnly && n.Visible != nil && *n.Visible {
			// Select the input first. An unsafe explicit URL must not trigger a fallback.
			item.URL = serviceURL(cmp.Or(n.URL, n.LANURL), hosts)
		}
		for _, ref := range n.ContainerIDs {
			id := "container:" + strings.TrimPrefix(ref, "container:")
			if host := containers[id]; host == "" || item.HostID != "" && host != item.HostID {
				continue
			}
			item.ContainerIDs = uniqueAdd(item.ContainerIDs, id)
			v.link(id, item.ID, "provides", "nav", "declared")
		}
		if len(item.ContainerIDs) == 0 {
			v.link(item.HostID, item.ID, "provides", "nav", "declared")
		}
		v.Nodes = append(v.Nodes, Node{ID: item.ID, Name: item.Name, Kind: "service", Status: item.Status})
		v.Services = append(v.Services, item)
	}
}
