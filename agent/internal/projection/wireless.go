package projection

import (
	"encoding/json"
	"strings"
)

type totals struct {
	AP      *int `json:"ap_number"`
	Online  *int `json:"ap_online"`
	Clients *int `json:"client_online"`
}
type association struct {
	MAC              string `json:"mac"`
	IP               string `json:"ip"`
	APID             string `json:"apId"`
	SSID             string `json:"ssid"`
	Band             string `json:"band"`
	RSSI             *int   `json:"rssi"`
	ConnectedSeconds *int64 `json:"connectedSeconds"`
	apName           string
}
type wireless struct {
	metadata
	Version    int                                `json:"version"`
	Controller struct{ ID, Name, IP, MAC string } `json:"controller"`
	Summary    totals                             `json:"summary"`
	APs        []AP                               `json:"aps"`
	Clients    []association                      `json:"clients"`
}

func (w *wireless) read(raw json.RawMessage) error {
	var x wireless
	if decode(raw, &x) != nil || x.Version != 1 || !idPattern.MatchString(x.Controller.ID) || safeText(x.Controller.Name) == "" {
		return errInvalid
	}
	x.Controller.IP = validIP(x.Controller.IP)
	x.Controller.MAC = macID(x.Controller.MAC)
	if x.APs == nil && x.Clients == nil {
		if err := x.readSLP(raw); err != nil {
			return err
		}
	}
	summary := x.Summary
	if x.APs == nil || x.Clients == nil || summary.AP == nil || summary.Clients == nil || summary.Online == nil ||
		*summary.AP != len(x.APs) || *summary.Clients != len(x.Clients) {
		return errInvalid
	}
	aps := map[string]*AP{}
	seen := map[string]bool{}
	online := 0
	for i := range x.APs {
		item := &x.APs[i]
		if !idPattern.MatchString(item.ID) || aps[item.ID] != nil || safeText(item.Name) == "" || item.Status != "online" && item.Status != "offline" {
			return errInvalid
		}
		if item.MAC != "" {
			item.MAC = macID(item.MAC)
			if item.MAC == "" || seen[item.MAC] || x.Controller.MAC == item.MAC {
				return errInvalid
			}
			seen[item.MAC] = true
		}
		aps[item.ID] = item
		item.ID = "ap:" + item.ID
		item.Model = safeText(item.Model)
		item.IP = validIP(item.IP)
		if item.Status == "online" {
			online++
		}
		if item.Radios == nil {
			item.Radios = []Radio{}
		}
		for i := range item.Radios {
			r := &item.Radios[i]
			if safeText(r.Band) == "" || r.Channel != nil && *r.Channel <= 0 || r.WidthMHz != nil && *r.WidthMHz <= 0 {
				return errInvalid
			}
			r.SSIDs = textList(r.SSIDs)
		}
		item.Clients = new(int)
	}
	if *summary.Online != online {
		return errInvalid
	}
	for i := range x.Clients {
		c := &x.Clients[i]
		c.MAC = macID(c.MAC)
		ap := aps[c.APID]
		if c.MAC == "" || seen[c.MAC] || c.MAC == x.Controller.MAC || ap == nil || ap.Status != "online" {
			return errInvalid
		}
		seen[c.MAC] = true
		c.APID = ap.ID
		c.apName = ap.Name
		c.IP = validIP(c.IP)
		c.SSID = safeText(c.SSID)
		c.Band = safeText(c.Band)
		if c.RSSI != nil && (*c.RSSI >= 0 || *c.RSSI < -127) {
			c.RSSI = nil
		}
		if c.ConnectedSeconds != nil && *c.ConnectedSeconds < 0 {
			c.ConnectedSeconds = nil
		}
		*ap.Clients++
	}
	*w = x
	return nil
}

// slpTables enumerates the only tables accepted from an existing, authorized
// collector. No login, controller URL or session material is required.
var slpTables = map[string]map[string]bool{
	"apmng_status": {"apmng_status": true, "ap_list": true},
	"apmng_set":    {"ap_list": true},
	"apmng_client": {"client_list": true},
	"apmng_rf":     {"rf_entry": true},
	"apmng_wserv":  {"wlan_serv": true},
}

type resultPage struct {
	Module, Table, Method string
	Offset                int
	Total                 *int
	Rows                  []json.RawMessage
}
type slpRow map[string]json.RawMessage

func readPages(raw json.RawMessage) (map[string][]slpRow, error) {
	var input struct {
		Pages []resultPage
	}
	if decode(raw, &input) != nil {
		return nil, errInvalid
	}
	merged := map[string][]slpRow{}
	counts := map[string]int{}
	for _, p := range input.Pages {
		if p.Method != "get" || !slpTables[p.Module][p.Table] || p.Total == nil || *p.Total < 0 || p.Rows == nil {
			return nil, errInvalid
		}
		key := p.Module + "/" + p.Table
		if expected, ok := counts[key]; ok && expected != *p.Total || p.Offset != len(merged[key]) {
			return nil, errInvalid
		}
		counts[key] = *p.Total
		if merged[key] == nil {
			merged[key] = []slpRow{}
		}
		for _, data := range p.Rows {
			row, err := unwrap(data)
			if err != nil {
				return nil, errInvalid
			}
			merged[key] = append(merged[key], row)
		}
	}
	for k, n := range counts {
		if n != len(merged[k]) {
			return nil, errInvalid
		}
	}
	return merged, nil
}

func unwrap(data json.RawMessage) (slpRow, error) {
	var row slpRow
	if decode(data, &row) != nil || len(row) == 0 {
		return nil, errInvalid
	}
	if len(row) == 1 {
		for _, value := range row {
			if strings.HasPrefix(string(value), "{") {
				var inner slpRow
				if decode(value, &inner) != nil || len(inner) == 0 {
					return nil, errInvalid
				}
				return inner, nil
			}
		}
	}
	return row, nil
}
