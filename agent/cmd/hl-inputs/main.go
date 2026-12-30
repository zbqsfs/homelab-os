// Common offline validator. No network access, no user-selected paths.
package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"homelab-agent/cmd/hl-inputs/publisher"
	"homelab-agent/internal/projection"
)

const limit = 4 << 20

var invalid = errors.New("refused")
var ttl = map[string]int64{"ips": 150, "ac": 150, "nav": 300, "status": 180, "pve": 180, "nas": 300}

type obj = map[string]any

func parse(raw []byte) (obj, error) { return publisher.Parse(raw) }

func printable(s string) bool {
	lower := strings.ToLower(s)
	for _, marker := range []string{"://", "bearer ", "private key", "hli1_", "token=", "password=", "secret=", "authorization:"} {
		if strings.Contains(lower, marker) {
			return false
		}
	}
	return len(s) <= 256 && !strings.ContainsRune(s, utf8.RuneError) && strings.IndexFunc(s, unicode.IsControl) < 0
}
func pick(x obj, keys string) (obj, error) {
	r := obj{}
	for _, k := range strings.Fields(keys) {
		v, ok := x[k]
		if !ok || v == nil {
			continue
		}
		switch y := v.(type) {
		case bool, json.Number:
		case string:
			if !printable(y) {
				return nil, invalid
			}
		case []any:
			if k != "sources" && k != "groups" {
				return nil, invalid
			}
			if len(y) > 128 {
				return nil, invalid
			}
			for _, item := range y {
				s, ok := item.(string)
				if !ok || !printable(s) {
					return nil, invalid
				}
			}
		default:
			return nil, invalid
		}
		r[k] = v
	}
	return r, nil
}
func list(x obj, name string, optional bool) ([]obj, error) {
	if x[name] == nil && optional {
		return []obj{}, nil
	}
	a, ok := x[name].([]any)
	if !ok || len(a) > 16384 {
		return nil, invalid
	}
	rows := make([]obj, len(a))
	for i, o := range a {
		rows[i], ok = o.(obj)
		if !ok {
			return nil, invalid
		}
	}
	return rows, nil
}
func truth(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case obj:
		return len(t) > 0
	case string:
		return t != ""
	case json.Number:
		return t != "0"
	}
	return false
}
func addresses(x obj) (obj, obj, error) {
	rows, e := list(x, "rows", false)
	if e != nil {
		return nil, nil, invalid
	}
	out := make([]obj, 0, len(rows))
	var ctrl obj
	controllers, aps := 0, 0
	names := map[string]string{}
	clients := []obj{}
	for _, r := range rows {
		row, e := pick(r, "ip fixed mismatch plan label")
		if e != nil {
			return nil, nil, invalid
		}
		ip, ok := row["ip"].(string)
		if !ok {
			return nil, nil, invalid
		}
		items, e := list(r, "devices", true)
		if e != nil {
			return nil, nil, invalid
		}
		devices := make([]obj, 0, len(items))
		for _, z := range items {
			dev, e := pick(z, "mac name alias groups sources expires state since bridge_age running network_connected wifi_absent")
			if e != nil {
				return nil, nil, invalid
			}
			if truth(z["controller"]) {
				ctrl = dev
				controllers++
			}
			if truth(z["managed_ap"]) {
				aps++
			}
			if ha, ok := z["ha"].(obj); ok {
				dev["ha"], e = pick(ha, "available total")
				if e != nil {
					return nil, nil, invalid
				}
			}
			if w, ok := z["wifi"].(obj); ok && w["ip"] == ip && !truth(z["wifi_absent"]) {
				if ap, ok := w["ap"].(string); ok && ap != "" && printable(ap) {
					names[ap] = fmt.Sprintf("ap%.8x", sha256.Sum256([]byte(ap)))
					dev["wifi"] = obj{"ip": ip, "ap": ap}
					clients = append(clients, obj{"apId": names[ap], "ip": ip, "mac": dev["mac"]})
				}
			}
			devices = append(devices, dev)
		}
		row["devices"] = devices
		out = append(out, row)
	}
	ips := obj{"rows": out, "updated": x["updated"]}
	obs, ok := x["observers"].(obj)
	count := func(k string, n int) bool { return obs[k] == json.Number(fmt.Sprint(n)) }
	if !ok || obs["ac"] != true || controllers != 1 || aps == 0 || aps != len(names) || !count("ap_total", aps) || !count("ap_online", aps) || !count("clients", len(clients)) || !count("matched", len(clients)) {
		return ips, nil, nil
	}
	labels := []string{}
	for n := range names {
		labels = append(labels, n)
	}
	sort.Strings(labels)
	apList := make([]obj, 0, aps)
	for _, n := range labels {
		apList = append(apList, obj{"id": names[n], "name": n, "status": "online"})
	}
	ac := obj{"version": 1, "updated": x["updated"], "summary": obj{"ap_number": aps, "ap_online": aps, "client_online": len(clients)}, "controller": obj{"id": ctrl["mac"], "name": ctrl["name"], "mac": ctrl["mac"]}, "aps": apList, "clients": clients}
	return ips, ac, nil
}

func shape(id string, x obj) (obj, error) {
	if id == "ips" {
		r, _, e := addresses(x)
		return r, e
	}
	r := obj{"updated": x["updated"]}
	arrays := map[string]string{}
	switch id {
	case "nav":
		arrays["groups"] = "id name title"
		arrays["services"] = "id disabled visible paused display_only name category group"
	case "status":
		arrays["services"] = "id disabled visible paused display_only status last_check_ts"
	case "ac":
		r["version"] = x["version"]
		for k, fields := range map[string]string{"controller": "id name mac", "summary": "ap_number ap_online client_online"} {
			o, ok := x[k].(obj)
			if !ok {
				return nil, invalid
			}
			z, e := pick(o, fields)
			if e != nil {
				return nil, invalid
			}
			r[k] = z
		}
		arrays["aps"] = "id name status"
		arrays["clients"] = "apId ip mac"
	case "pve", "nas":
		r["version"] = x["version"]
		arrays["hosts"] = "id name"
		arrays["volumes"] = "id hostId name kind total used"
		if id == "pve" {
			arrays["hosts"] += " cpu memoryTotal memoryUsed"
			arrays["vms"] = arrays["hosts"] + " hostId"
			arrays["interfaces"] = "id kind name hostId vmId bridgeId"
		}
	default:
		return nil, invalid
	}
	for key, fields := range arrays {
		a, e := list(x, key, false)
		if e != nil {
			return nil, invalid
		}
		if (id == "pve" || id == "nas") && len(a) == 0 {
			return nil, invalid
		}
		for i, v := range a {
			a[i], e = pick(v, fields)
			if e != nil {
				return nil, invalid
			}
		}
		r[key] = a
	}
	return r, nil
}
func validMeta(x obj) bool {
	if v, ok := x["stale"]; ok && v != false {
		return false
	}
	if _, ok := x["auth"]; ok {
		return false
	}
	for k := range x {
		if k != strings.ToLower(k) && (strings.EqualFold(k, "updated") || strings.EqualFold(k, "stale") || strings.EqualFold(k, "auth")) {
			return false
		}
	}
	return true
}
func validate(id string, b []byte, now time.Time) error {
	if len(b) > limit || ttl[id] == 0 {
		return invalid
	}
	sample, ok := projection.SampleTime(id, b)
	if !ok || sample.After(now) || now.Sub(sample) >= time.Duration(ttl[id])*time.Second || projection.Validate(id, b) != nil {
		return invalid
	}
	return nil
}
func project(id string, raw []byte, now time.Time) ([]byte, error) {
	x, e := parse(raw)
	if e != nil || !validMeta(x) || ttl[id] == 0 {
		return nil, invalid
	}
	y, e := shape(id, x)
	if e != nil {
		return nil, invalid
	}
	b, e := json.Marshal(y)
	if e != nil || validate(id, b, now) != nil {
		return nil, invalid
	}
	return b, nil
}
func domain(id string, body []byte) []byte {
	return append([]byte("homelab-projection-v1\x00"+id+"\x00"), body...)
}
func sign(id string, seed [32]byte, body []byte) []byte {
	key := ed25519.NewKeyFromSeed(seed[:])
	defer clear(key)
	return append(ed25519.Sign(key, domain(id, body)), body...)
}

func manifest(conf []byte, machine, id string, expected ed25519.PublicKey) error {
	if ttl[id] == 0 {
		return invalid
	}
	return publisher.Manifest(conf, machine, id, expected)
}
