package observe

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"homelab-agent/internal/auth"
)

func TestRestartLeavesBusinessStateAlone(t *testing.T) {
	p := testProfile(t)
	dir := p.DataDir
	a, err := auth.BuildConfig("SyntheticOnly!89", nil)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(dir, "auth.json"), encoded(t, a), 0600))
	for _, file := range []string{"device-policies.json", "alerts.json", "rules.json", "api-tokens.json", "firewall", "dhcp", "sysctl.conf", "fan", "proxy.yaml"} {
		must(t, os.WriteFile(filepath.Join(dir, file), []byte(`{"enabled":true,"legacy":true}`), 0600))
	}
	fingerprint := func() map[string][32]byte {
		m := map[string][32]byte{}
		files, err := os.ReadDir(dir)
		must(t, err)
		for _, f := range files {
			if !strings.HasPrefix(f.Name(), "history.db") {
				b, err := os.ReadFile(filepath.Join(dir, f.Name()))
				must(t, err)
				m[f.Name()] = sha256.Sum256(b)
			}
		}
		return m
	}
	before := fingerprint()
	marker := filepath.Join(dir, "nikki-mixin.pending-rollback.yaml")
	must(t, os.WriteFile(marker, []byte("pending"), 0600))
	if pending(dir) == nil {
		t.Fatal("rollback ignored")
	}
	if b, err := os.ReadFile(marker); err != nil || string(b) != "pending" {
		t.Fatal("pending recovery modified")
	}
	must(t, os.Remove(marker))
	var mu sync.Mutex
	calls := map[string]int{}
	for range 2 {
		p, err := Load(dir)
		must(t, err)
		h, err := openHistory(dir, 7, func() error { return nil }, instant)
		must(t, err)
		e := newEngine(p, h)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		must(t, e.run(ctx, func(_ context.Context, id string, src Source) (json.RawMessage, error) {
			mu.Lock()
			defer mu.Unlock()
			calls[id]++
			if _, ok := p.Sources[id]; !ok {
				t.Errorf("unexpected operation %s", id)
			}
			return nil, denied
		}))
		cancel()
		must(t, h.db.Close())
	}
	for id, n := range calls {
		if n != 2 {
			t.Fatalf("%s retried after denial %d", id, n)
		}
	}
	if len(calls) != len(p.Sources) || !reflect.DeepEqual(before, fingerprint()) {
		t.Fatal("unexpected action or changed business state")
	}
	t.Logf("2 starts, per-source attempts=%v, %d protected files unchanged", calls, len(before))
}

func cpu() float64 {
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) != nil {
		return -1
	}
	return float64(usage.Utime.Nano()+usage.Stime.Nano()) / 1e9
}
func resident() string {
	b, _ := os.ReadFile("/proc/self/status")
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			return strings.Join(strings.Fields(line)[1:], " ")
		}
	}
	return "unknown"
}
func dataSize(dir string) int64 {
	var size int64
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if f, err := os.Stat(filepath.Join(dir, "history.db"+suffix)); err == nil {
			size += f.Size()
		}
	}
	return size
}

// Synthetic process sample, opt-in so routine unit tests do not sleep.
// It intentionally excludes host collectors, network latency and forwarding.
func TestResourceSample(t *testing.T) {
	if os.Getenv("HL_FIXTURE_COST") != "yes" {
		t.Skip("opt-in 20s local resource sample")
	}
	e := fixture(t)
	start := instant
	for _, mode := range []string{"idle", "dashboard", "connections-1500", "disk"} {
		if mode == "connections-1500" {
			var b bytes.Buffer
			b.WriteString(`{"connections":[`)
			for i := range 1500 {
				if i != 0 {
					b.WriteByte(',')
				}
				fmt.Fprintf(&b, `{"id":"x%d","chains":["DIRECT"],"upload":500,"download":500,"metadata":{"network":"tcp"}}`, i)
			}
			b.WriteString("]}")
			e.entries["connections"].accept(e.profile.Sources["connections"], b.Bytes(), nil, start)
		}
		if mode == "disk" {
			e.entries["connections"].Status = "unavailable"
		}
		runtime.GC()
		begin, c, db := time.Now(), cpu(), dataSize(e.profile.DataDir)
		rss := resident()
		size := 0
		for i := 0; i < 5; i++ {
			start = start.Add(time.Second)
			count := &pair{uint64(start.Unix() * 1000), uint64(start.Unix() * 1500)}
			e.entries["wan"].accept(e.profile.Sources["wan"], encoded(t, counters{Up: true, Device: "w", Physical: count}), nil, start)
			if mode == "connections-1500" {
				x := e.entries["connections"]
				x.accept(e.profile.Sources["connections"], x.raw, nil, start)
			}
			e.refresh(start)
			if mode != "idle" {
				size = len(encoded(t, e.snapshot(start)))
			}
			if mode == "disk" {
				must(t, e.hist.flush(start.UnixMilli()))
			}
			time.Sleep(time.Until(begin.Add(time.Duration(i+1) * time.Second)))
		}
		if e.storageError {
			t.Fatal("storage error")
		}
		t.Logf("%s, elapsed %.2fs, CPU %.3fs, RSS %s to %s, DB+WAL+SHM %d to %d B, JSON %d B", mode, time.Since(begin).Seconds(), cpu()-c, rss, resident(), db, dataSize(e.profile.DataDir), size)
	}
}

func TestTrialPrerequisitesLost(t *testing.T) {
	e := fixture(t)
	a, err := auth.BuildConfig("SyntheticOnly!89", nil)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(e.profile.DataDir, "auth.json"), encoded(t, a), 0600))
	e.hist.ready = func() error { return os.ErrPermission }
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	err = e.run(ctx, func(context.Context, string, Source) (json.RawMessage, error) { return nil, denied })
	if err == nil || !e.storageError || ctx.Err() != nil {
		t.Fatal("did not stop on missing volume", err)
	}
}
