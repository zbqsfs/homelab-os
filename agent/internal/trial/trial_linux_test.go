package trial

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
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
				duration = 100 * time.Millisecond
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
				want = context.Canceled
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
	if err := Watch(t.Context(), t.TempDir(), false, 100*time.Millisecond, &out); err != nil || !bytes.Contains(out.Bytes(), []byte("finished")) {
		t.Fatal(err, out.String())
	}
	if err := Watch(t.Context(), t.TempDir(), true, 73*time.Hour, &out); err == nil {
		t.Fatal("unbounded")
	}
}

func TestHistoryWhileRunning(t *testing.T) {
	dir := t.TempDir()
	if _, err := historySize(dir, false); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "history.db")
	if err := os.WriteFile(file+"-wal", []byte("wal"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := historySize(dir, true); err == nil {
		t.Fatal("missing primary file")
	}
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := historySize(dir, true); err == nil {
		t.Fatal("empty primary file")
	}
	if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if n, err := historySize(dir, true); err != nil || n != 10 {
		t.Fatal(n, err)
	}
	if err := os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := historySize(dir, true); err == nil {
		t.Fatal("unprotected file")
	}
}

func TestLimitsReadBack(t *testing.T) {
	want := [][2]string{{"memory.max", "536870912"}, {"memory.high", "402653184"}, {"cpu.max", "30000 20000"}, {"cpu.weight", "25"}, {"pids.max", "512"}, {"memory.oom.group", "1"}}
	if !slices.Equal(Limits(), want) {
		t.Fatal("unexpected observer limits")
	}
	dir := t.TempDir()
	write := func(key, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, key), []byte(value+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if checkLimits(dir) == nil {
		t.Fatal("accepted missing limits")
	}
	for _, setting := range Limits() {
		write(setting[0], setting[1])
	}
	if err := checkLimits(dir); err != nil {
		t.Fatal(err)
	}
	for _, setting := range Limits() {
		write(setting[0], "max")
		if checkLimits(dir) == nil {
			t.Fatalf("accepted changed %s", setting[0])
		}
		write(setting[0], setting[1])
	}
}

func TestWatchFinalReading(t *testing.T) {
	for _, mode := range []string{"normal", "oom", "blocked", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				start := time.Now()
				release := make(chan struct{})
				defer close(release)
				var out bytes.Buffer
				var n uint64
				err := watch(ctx, time.Minute, &out, func() (sample, Report, error) {
					n++
					s := sample{at: time.Now(), total: n * 100, busy: n}
					if n == 3 {
						switch mode {
						case "oom":
							s.oom++
						case "blocked":
							<-release
						case "canceled":
							cancel()
						}
					}
					return s, Report{Phase: "trial", Free: 80}, nil
				})
				synctest.Wait()
				if n != 3 || time.Since(start) > time.Minute+2*time.Second {
					t.Fatalf("samples=%d elapsed=%v", n, time.Since(start))
				}
				ok := mode == "normal"
				if (err == nil) != ok || bytes.Contains(out.Bytes(), []byte(`"finished":true`)) != ok {
					t.Fatalf("unexpected completion: %v %s", err, &out)
				}
				if ok && !bytes.Contains(out.Bytes(), []byte(`"elapsedNanos":60000000000`)) {
					t.Fatal("missing final monotonic timestamp")
				}
				if mode == "oom" && !bytes.Contains(out.Bytes(), []byte(`"stop":"group-oom"`)) {
					t.Fatal("missed final OOM")
				}
			})
		})
	}
}

// Exercise the 72h boundary on the synthetic clock. Pressure begins before
// the old deadline and must trip five minutes later without resetting.
func TestServiceWatchBeyondTrialLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const boundary = int(72 * time.Hour / (30 * time.Second))
		var reads, reports int
		out := writeFunc(func(line []byte) (int, error) {
			if !bytes.Contains(line, []byte(`"phase":"service"`)) || bytes.Contains(line, []byte("finished")) {
				return 0, errors.New("expected continuous service sample")
			}
			reports++
			return len(line), nil
		})
		err := watchLoop(t.Context(), 0, out, func() (sample, Report, error) {
			s := sample{
				at: time.Now(), total: uint64(100 * reads), busy: uint64(10 * reads),
				cpu: uint64(max(reads-boundary+5, 0)) * 5_000_000,
			}
			reads++
			return s, Report{Phase: "trial", Free: 80}, nil
		})
		synctest.Wait()
		if err == nil || err.Error() != "cpu-above-15-percent" || reads != boundary+6 || reports != reads {
			t.Fatalf("continuous CPU budget: reads=%d reports=%d err=%v", reads, reports, err)
		}
	})
}

func TestServiceWatchStops(t *testing.T) {
	for _, why := range []string{"group-oom", "disk-below-20-percent", "rss-above-300-MiB", "counter-gap", "cancel", "slow-read", "failed-output"} {
		t.Run(why, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				release := make(chan struct{})
				defer close(release)
				var n uint64
				out := writeFunc(func(b []byte) (int, error) {
					if why == "failed-output" {
						return 0, io.ErrClosedPipe
					}
					return len(b), nil
				})
				err := watchLoop(ctx, 0, out, func() (sample, Report, error) {
					n++
					if n > 4 {
						return sample{}, Report{}, errors.New("expected service to stop")
					}
					s := sample{at: time.Now(), total: 100 * n, busy: 10 * n}
					r := Report{Phase: "trial", Free: 80}
					switch why {
					case "group-oom":
						s.oom = n
					case "rss-above-300-MiB":
						s.rss = 300*1024 + 1
					case "disk-below-20-percent":
						r.Free = 19
					case "counter-gap":
						s.total = 10
					case "cancel":
						cancel()
					case "slow-read":
						<-release
					}
					return s, r, nil
				})
				synctest.Wait()
				switch why {
				case "cancel":
					if err != context.Canceled {
						t.Fatalf("stop: %v", err)
					}
				case "slow-read":
					if err == nil || err.Error() != "trial counter read timed out" {
						t.Fatalf("slow-read: %v", err)
					}
				case "failed-output":
					if !errors.Is(err, io.ErrClosedPipe) {
						t.Fatalf("output: %v", err)
					}
				default:
					if err == nil || err.Error() != why {
						t.Fatalf("expected %s: %v", why, err)
					}
				}
			})
		})
	}
}
