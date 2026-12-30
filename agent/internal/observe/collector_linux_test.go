package observe

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homelab-agent/internal/projection"
)

func TestCollectorSignedViews(t *testing.T) {
	pk, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1800000000, 0)
	body := []byte(`{"version":1,"updated":1799999999,"rooms":[{"id":"a","status":"available","name":"Lab","presence":true}],"bluetooth":[]}`)
	sign := func(data []byte) []byte {
		return append(ed25519.Sign(key, append([]byte("homelab-projection-v1\x00ha\x00"), data...)), data...)
	}
	pub := sign(body)
	raw, err := checkPublication("ha", pk, pub, now)
	if err != nil || projection.Validate("ha", raw) != nil {
		t.Fatal("fresh HA")
	}
	for _, tc := range []struct {
		id  string
		pub []byte
		at  time.Time
	}{
		{"ac", pub, now}, {"ha", pub[:10], now}, {"ha", pub, now.Add(149 * time.Second)}, {"ha", pub, now.Add(-2 * time.Second)},
		{"ha", sign([]byte(`{"version":1,"rooms":[]}`)), now}, {"devices", pub, now},
	} {
		if _, e := checkPublication(tc.id, pk, tc.pub, tc.at); e == nil {
			t.Fatal("unsafe view accepted")
		}
	}
	pub[len(pub)-1] ^= 1
	if _, e := checkPublication("ha", pk, pub, now); e == nil {
		t.Fatal("tampered")
	}
}
func TestCollectorOptIn(t *testing.T) {
	pk, _, e := ed25519.GenerateKey(nil)
	if e != nil {
		t.Fatal(e)
	}
	key := hex.EncodeToString(pk)
	m := strings.Repeat("a", 64)
	cfg := collectorConfig{1, m, true, map[string]string{"ha": key}}
	raw, _ := json.Marshal(cfg)
	src := map[string]Source{"wan": {Interval: 1, TTL: 4, Timeout: 2}}
	keys, e := parseCollector(raw, m, src)
	if e != nil || len(keys) != 1 || len(src) != 3 || !src["ha"].localView || src["wan"].Interval != 1 || src["devices"].Interval != 30 || src["devices"].TTL != 45 {
		t.Fatal("scope")
	}
	if _, e := parseCollector(raw, m, src); e == nil {
		t.Fatal("replaces configured source")
	}
	if _, e := parseCollector(raw, strings.Repeat("b", 64), map[string]Source{}); e == nil {
		t.Fatal("machine")
	}
	for _, k := range []map[string]string{{"ha": key, "ac": key}, {"ha": "invalid"}, {"wan": key}, {"connections": key}, {"../ha": key}, {"ha": strings.Repeat("0", 64)}} {
		cfg.Keys = k
		data, _ := json.Marshal(cfg)
		if _, e := parseCollector(data, m, map[string]Source{}); e == nil {
			t.Fatal("excess scope")
		}
	}
}
func TestCollectorFileSafety(t *testing.T) {
	if os.Geteuid() != 0 {
		return
	}
	d := t.TempDir()
	dir := filepath.Join(d, feedDir)
	p := filepath.Join(dir, "ha.view")
	if os.Mkdir(dir, 0700) != nil || os.WriteFile(p, []byte("ok"), 0600) != nil {
		t.Fatal("setup")
	}
	read := func(ok bool) {
		data, e := protectedInput(d, "ha.view", 2, false)
		if (e == nil && string(data) == "ok") != ok {
			t.Fatal("protected input", e)
		}
	}
	read(true)
	if _, e := protectedInput(d, "ha.view", 1, false); e == nil {
		t.Fatal("oversize")
	}
	if os.Chmod(p, 0644) != nil {
		t.Fatal("chmod")
	}
	read(false)
	if os.Chmod(p, 0600) != nil || os.Link(p, p+".x") != nil {
		t.Fatal("link")
	}
	read(false)
	if os.Remove(p) != nil || os.Symlink(p+".x", p) != nil {
		t.Fatal("symlink")
	}
	read(false)
}
