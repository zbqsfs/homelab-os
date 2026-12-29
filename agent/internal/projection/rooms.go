package projection

import (
	"cmp"
	"slices"
	"strings"

	"homelab-agent/internal/config"
)

// MapRooms applies explicit area IDs, never substring matches or guesses from
// radio attachment. Ambiguous remaps leave the original graph intact.
func (v *View) MapRooms(mappings map[string]config.RoomMapping) {
	if len(mappings) == 0 {
		return
	}
	next := slices.Clone(v.Rooms)
	ids := map[string]string{}
	order := map[string]int{}
	reserved := map[string]bool{}
	for i, r := range next {
		dest := r.ID
		key := strings.TrimPrefix(r.ID, "room:")
		if m, ok := mappings[key]; ok {
			if !idPattern.MatchString(m.RoomID) {
				return
			}
			dest = "room:" + m.RoomID
			next[i].Name = cmp.Or(safeText(m.RoomName), r.Name)
			order[dest] = m.Order
		}
		if reserved[dest] {
			return
		}
		reserved[dest] = true
		ids[r.ID] = dest
		next[i].ID = dest
	}
	slices.SortStableFunc(next, func(a, b Room) int { return cmp.Compare(order[a.ID], order[b.ID]) })
	v.Rooms = next
	for i, b := range v.Bluetooth {
		if id, ok := ids[b.RoomID]; ok {
			v.Bluetooth[i].RoomID = id
		}
	}
}
