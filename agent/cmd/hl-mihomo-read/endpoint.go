package main

import (
	"encoding/hex"
	"encoding/json"

	"homelab-agent/cmd/hl-inputs/publisher"
)

// The operator pins the exact two local programs used by this reader.
// No path, hostname, token or arbitrary command is configurable.
type settings struct {
	port              int
	coreHash, uciHash string
}

func digest(s string) bool {
	b, e := hex.DecodeString(s)
	return e == nil && len(b) == 32 && hex.EncodeToString(b) == s && [32]byte(b) != [32]byte{}
}

func decodeSettings(raw []byte) (settings, error) {
	m, e := publisher.Parse(raw)
	if len(raw) > 1024 || e != nil || len(m) != 4 || m["version"] != json.Number("1") {
		return settings{}, invalid
	}
	num, ok := m["port"].(json.Number)
	port, e := num.Int64()
	if !ok || e != nil || port < 1 || port > 65535 {
		return settings{}, invalid
	}
	core, _ := m["coreSha256"].(string)
	uci, _ := m["uciSha256"].(string)
	if !digest(core) || !digest(uci) || core == uci {
		return settings{}, invalid
	}
	return settings{int(port), core, uci}, nil
}
