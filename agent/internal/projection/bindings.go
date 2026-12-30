package projection

import "time"

// eligible requires address-specific presence. An online MAC at its other
// address, a reservation, or a current lease alone is insufficient.
func (a AddressRecord) eligible(nowMS int64) bool {
	return a.present && !a.ambiguous && !a.Historical && !a.Conflict &&
		a.Since >= 0 && a.Since <= nowMS && (a.LeaseUntil == 0 || a.LeaseUntil > nowMS)
}

// MeterAddresses returns online, non-conflicting addresses valid at the
// supplied time. Current AC and macvlan addresses without Homeport records
// have already passed their own per-address presence checks.
func (d Device) MeterAddresses(nowMS int64) []string {
	if d.Status != "online" || d.Conflict || d.MAC == "" || nowMS <= 0 {
		return nil
	}
	denied := map[string]bool{}
	for _, a := range d.AddressHistory {
		if !a.Historical && !a.eligible(nowMS) {
			denied[a.IP] = true
		}
	}
	var active []string
	for _, ip := range d.Addresses {
		if ip != "" && !denied[ip] {
			active = append(active, ip)
		}
	}
	return active
}

// BindingTracker retains no connection data. It only brackets flow starts
// between two positive address publications for the same unexpired lease.
// The lower bound is when we first saw the record, not a guessed lease start.
// The zero value is ready for a new clock/session. Call under the engine lock.
type BindingTracker struct {
	windows                           map[string]observation
	publication, expiresAt, checkedAt int64
}
type observation struct {
	id                    string
	leaseUntil, firstSeen int64
}

// Apply runs after BuildWithHosts. All timestamps except now are Unix ms.
// Never promote a repeated read of the same publication to a second witness,
// and never copy an observed lower bound into the upstream "since" field.
func (b *BindingTracker) Apply(v *View, now time.Time, published, expiresAt, flowsAt int64) {
	ms := now.UnixMilli()
	live := published > 0 && published <= ms && ms < expiresAt && published >= b.publication && ms >= b.checkedAt
	if !live || ms >= b.expiresAt {
		*b = BindingTracker{}
	}
	next := make(map[string]observation)
	if live {
		for _, d := range v.Devices {
			if d.Conflict || d.Status != "online" || d.LastSeen > ms {
				continue
			}
			for _, a := range d.AddressHistory {
				// This path requires positive evidence in the published row itself.
				// AC and NAS may independently corroborate an explicit "since", but
				// cannot turn a cached/offline Homeport row into two observations.
				if !a.eligible(ms) || !a.published || a.Since != 0 || a.LeaseUntil == 0 {
					continue
				}
				o := b.windows[a.IP]
				if o.id != d.ID || o.leaseUntil != a.LeaseUntil {
					o = observation{id: d.ID, leaseUntil: a.LeaseUntil, firstSeen: ms}
				}
				next[a.IP] = o
			}
		}
		*b = BindingTracker{windows: next, publication: published, expiresAt: expiresAt, checkedAt: ms}
	}
	for i := range v.Proxy.Connections {
		c := &v.Proxy.Connections[i]
		if !live || c.start <= 0 || c.start > flowsAt || flowsAt > ms {
			c.DeviceID, c.OwnerBasis = "", ""
			continue
		}
		if c.OwnerBasis == "since" {
			continue
		}
		c.DeviceID, c.OwnerBasis = "", ""
		if o, ok := next[c.SourceIP]; ok && c.start > o.firstSeen && c.start <= published {
			c.DeviceID, c.OwnerBasis = o.id, "observed"
		}
	}
}
