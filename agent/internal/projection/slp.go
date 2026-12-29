package projection

import (
	"cmp"
	"encoding/json"
	"net/url"
	"strconv"
)

func (row slpRow) text(key string) string {
	data := row[key]
	if len(data) == 0 {
		return ""
	}
	var value string
	if data[0] == '"' {
		if json.Unmarshal(data, &value) != nil {
			return ""
		}
	} else {
		if _, err := strconv.ParseInt(string(data), 10, 64); err != nil {
			return ""
		}
		value = string(data)
	}
	// SLP values can be percent-encoded. A literal + is not a space.
	decoded, err := url.PathUnescape(value)
	if err != nil {
		return ""
	}
	return safeText(decoded)
}
func (row slpRow) number(key string) *int {
	value, err := strconv.Atoi(row.text(key))
	if err != nil {
		return nil
	}
	return &value
}

func (w *wireless) readSLP(raw json.RawMessage) error {
	tables, err := readPages(raw)
	if err != nil {
		return err
	}
	summary := tables["apmng_status/apmng_status"]
	configs, actual := tables["apmng_set/ap_list"], tables["apmng_status/ap_list"]
	clients := tables["apmng_client/client_list"]
	if len(summary) != 1 || configs == nil || actual == nil || clients == nil || len(configs) != len(actual) {
		return errInvalid
	}
	w.Summary = totals{AP: summary[0].number("ap_number"), Online: summary[0].number("ap_online"), Clients: summary[0].number("client_online")}
	states := map[string]string{}
	for _, row := range configs {
		id := row.text("entry_id")
		if !idPattern.MatchString(id) || states[id] != "" {
			return errInvalid
		}
		// Only known state codes are interpreted. Unknown codes invalidate
		// the observation rather than being reported as a mass outage.
		switch row.text("status") {
		case "2":
			states[id] = "online"
		case "0":
			states[id] = "offline"
		default:
			return errInvalid
		}
	}
	w.APs = make([]AP, 0, len(actual))
	byName := map[string]string{}
	for _, row := range actual {
		id := row.text("entry_id")
		if states[id] == "" {
			return errInvalid
		}
		ap := AP{
			ID: id, Status: states[id], Name: row.text("entry_name"),
			MAC: row.text("mac"), IP: row.text("ip"), Model: row.text("model_name"),
		}
		delete(states, id)
		if _, ok := byName[ap.Name]; ok {
			byName[ap.Name] = ""
		} else {
			byName[ap.Name] = id
		}
		w.APs = append(w.APs, ap)
	}
	if err := w.readRadios(tables["apmng_rf/rf_entry"], tables["apmng_wserv/wlan_serv"]); err != nil {
		return err
	}
	w.Clients = []association{}
	for _, row := range clients {
		c := association{
			MAC: row.text("mac"), IP: row.text("ip"), APID: row.text("ap_id"), SSID: row.text("ssid"),
		}
		if c.APID == "" {
			c.APID = byName[row.text("ap_name")]
		}
		if id := byName[row.text("ap_name")]; id != "" && id != c.APID {
			return errInvalid
		}
		if v := row.number("connect_time"); v != nil {
			seconds := int64(*v)
			c.ConnectedSeconds = &seconds
		}
		if r := row["rf_entry"]; r != nil {
			if err := c.clientRadios(r); err != nil {
				return err
			}
		}
		w.Clients = append(w.Clients, c)
	}
	return nil
}

func (w *wireless) readRadios(rows, ssids []slpRow) error {
	aps := map[string]*AP{}
	for i := range w.APs {
		aps[w.APs[i].ID] = &w.APs[i]
	}
	names := map[[2]string][]string{}
	for _, row := range ssids {
		id := row.text("ap_id")
		if aps[id] == nil || row.text("rf_id") == "" {
			return errInvalid
		}
		k := [2]string{id, row.text("rf_id")}
		names[k] = uniqueAdd(names[k], row.text("ssid"))
	}
	seen := map[[2]string]bool{}
	for _, row := range rows {
		ap := aps[row.text("ap_id")]
		id := row.text("entry_id")
		if ap == nil || id == "" {
			return errInvalid
		}
		k := [2]string{ap.ID, id}
		if seen[k] {
			return errInvalid
		}
		seen[k] = true
		ap.Radios = append(ap.Radios, Radio{
			Band: row.text("freq_name"), Channel: row.number("channel"), WidthMHz: row.number("width_mhz"),
			PowerDBm: row.number("power_dbm"), SSIDs: uniqueAdd(names[k], row.text("ssid")),
		})
	}
	for k := range names {
		if !seen[k] {
			return errInvalid
		}
	}
	return nil
}

func (c *association) clientRadios(data json.RawMessage) error {
	var rows []json.RawMessage
	if decode(data, &rows) != nil {
		return errInvalid
	}
	var selected slpRow
	for _, item := range rows {
		row, err := unwrap(item)
		if err != nil {
			return err
		}
		if row.text("freq_name") == "" && row.number("rssi") == nil {
			continue
		}
		if len(rows) == 1 || row.text("active") == "1" {
			if selected != nil {
				return errInvalid
			}
			selected = row
		}
	}
	// A single client with several radios needs an explicit active entry.
	// No guessed band or strongest-signal heuristic.
	if selected != nil {
		c.Band = selected.text("freq_name")
		c.RSSI = selected.number("rssi")
		c.SSID = cmp.Or(c.SSID, selected.text("ssid"))
	}
	return nil
}
