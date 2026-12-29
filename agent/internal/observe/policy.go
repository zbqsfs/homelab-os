package observe

import "slices"

// Preview describes the real execution domain without serializing an
// executable command, proposing a VLAN, or claiming L2 coverage.
type intent struct {
	ID     string `json:"id"`
	Action string `json:"action"`
}

var scopes = map[string]string{
	"pause": "nft/prerouting+forward", "download": "tc/br-lan/htb", "upload": "nft/prerouting/meter",
	"quota": "nft/prerouting/daily", "schedule": "nft/prerouting/weekly", "role": "registry",
	"isolate": "bridge/forward", "dhcp": "uci/dhcp", "dns": "dnsmasq/hosts", "forward": "uci/firewall",
}

func (e *engine) preview(r intent) (map[string]any, bool) {
	scope, ok := scopes[r.Action]
	if !ok {
		return nil, false
	}
	reason := "unknown"
	for _, d := range e.view.Devices {
		if d.ID != r.ID {
			continue
		}
		switch {
		case slices.Contains(e.protected(), d.ID):
			reason = "protected"
		case d.Conflict:
			reason = "conflict"
		case d.Status == "online" && d.MAC != "" && len(d.Addresses) > 0:
			reason = "observe"
		}
	}
	return map[string]any{"allowed": false, "reason": reason, "scope": scope}, true
}
