package trial

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

func TestBudget(t *testing.T) {
	for _, why := range []string{"disk-below-20-percent", "cpu-above-15-percent", "group-oom", "rss-above-300-MiB", "counter-gap", ""} {
		t.Run(why, func(t *testing.T) {
			start := time.Unix(1000, 0)
			m := monitor{start: start}
			var got string
			for i := 0; i <= 10; i++ {
				s := sample{at: start.Add(time.Duration(i) * 30 * time.Second), total: uint64(100 * i), busy: uint64(5 * i), cpu: uint64(4500000 * i)}
				r := Report{Phase: "trial", Free: 20}
				switch why {
				case "disk-below-20-percent":
					r.Free = 19.9
				case "cpu-above-15-percent":
					s.cpu += uint64(i)
				case "group-oom":
					s.oom = uint64(i)
				case "rss-above-300-MiB":
					s.rss = 300*1024 + 1
				case "counter-gap":
					s.total = 0
				}
				m.evaluate(s, &r)
				if r.Stop != "" {
					got = r.Stop
					if why == "cpu-above-15-percent" && i != 10 {
						t.Fatal("early stop")
					}
					break
				}
			}
			if got != why {
				t.Fatal(got)
			}
		})
	}
}

func TestThrottlingCounterRollback(t *testing.T) {
	now := time.Now()
	m := monitor{start: now, last: sample{at: now, total: 100, throttled: 12}}
	r := Report{Phase: "trial", Free: 50}
	m.evaluate(sample{at: now.Add(30 * time.Second), total: 200, throttled: 11}, &r)
	if r.Stop != "counter-gap" {
		t.Fatal("counter rollback not detected")
	}
}

type writeFunc func([]byte) (int, error)

func (w writeFunc) Write(b []byte) (int, error) { return w(b) }

func TestWatchBlockedOutput(t *testing.T) {
	for _, mode := range []string{"cancel", "cancel-finished", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			entered := make(chan struct{})
			release := make(chan struct{})
			defer close(release)
			w := writeFunc(func(b []byte) (int, error) {
				if mode != "cancel-finished" || bytes.Contains(b, []byte(`"finished":true`)) {
					close(entered)
					<-release
				}
				return len(b), nil
			})
			duration := time.Hour
			if mode == "cancel-finished" {
				duration = time.Millisecond
			}
			done := make(chan error, 1)
			go func() { done <- Watch(ctx, dir, false, duration, w) }()
			select {
			case <-entered:
			case err := <-done:
				t.Fatalf("watch stopped before write: %v", err)
			case <-time.After(2 * time.Second):
				t.Fatal("report not started")
			}
			limit := time.Second
			var want error
			if mode == "timeout" {
				limit = 3 * time.Second
				want = errSlowOutput
			} else {
				cancel()
			}
			select {
			case err := <-done:
				if !errors.Is(err, want) {
					t.Fatalf("got %v, want %v", err, want)
				}
			case <-time.After(limit):
				t.Fatal("watch still waiting for output")
			}
		})
	}
}

func TestWatchFailedOutput(t *testing.T) {
	for _, tc := range []struct {
		name   string
		output writeFunc
		want   error
	}{
		{"short", func([]byte) (int, error) { return 0, nil }, io.ErrShortWrite},
		{"closed", func([]byte) (int, error) { return 0, io.ErrClosedPipe }, io.ErrClosedPipe},
		{"panic", func([]byte) (int, error) { panic("private output failure") }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Watch(t.Context(), t.TempDir(), false, time.Hour, tc.output)
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) || tc.want == nil && err.Error() != "trial report output failed" {
				t.Fatalf("unexpected error %v", err)
			}
		})
	}
}
func TestBaseline(t *testing.T) {
	var out bytes.Buffer
	if err := Watch(t.Context(), t.TempDir(), false, time.Millisecond, &out); err != nil || !bytes.Contains(out.Bytes(), []byte("finished")) {
		t.Fatal(err, out.String())
	}
	if err := Watch(t.Context(), t.TempDir(), true, 73*time.Hour, &out); err == nil {
		t.Fatal("unbounded")
	}
}
