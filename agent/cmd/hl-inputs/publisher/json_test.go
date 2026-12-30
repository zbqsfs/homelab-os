package publisher

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func TestBoundManifest(t *testing.T) {
	machine := strings.Repeat("a", 64)
	pk := make(ed25519.PublicKey, 32)
	pk[0] = 1
	key := hex.EncodeToString(pk)
	keys := obj{"mihomo": key}
	data := func() []byte {
		b, e := json.Marshal(obj{"version": 1, "machine": machine, "keys": keys})
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	if Manifest(data(), machine, "mihomo", pk) != nil {
		t.Fatal("correct binding rejected")
	}
	for _, id := range []string{"ha", "devices", "pve", "unknown"} {
		if Manifest(data(), machine, id, pk) == nil {
			t.Fatal("unexpected target", id)
		}
	}
	keys["ha"] = key
	if Manifest(data(), machine, "mihomo", pk) == nil {
		t.Fatal("shared key")
	}
	delete(keys, "ha")
	for _, bad := range []string{strings.Repeat("z", 64), strings.Repeat("0", 64), strings.Repeat("A", 64), ""} {
		machine = bad
		if Manifest(data(), machine, "mihomo", pk) == nil {
			t.Fatal("invalid host accepted")
		}
	}
}

func TestParseRejectsAmbiguity(t *testing.T) {
	for _, raw := range []string{"", "0", "[]", "{}[]", "{\"one\":{\"k\":1,\"k\":2}}", "{\"k\":1,\"\\u006b\":2}", strings.Repeat("{\"k\":", 28) + "1" + strings.Repeat("}", 28), "{\"k\":\"\xff\"}"} {
		if _, e := Parse([]byte(raw)); e == nil {
			t.Fatal("invalid JSON accepted")
		}
	}
}
