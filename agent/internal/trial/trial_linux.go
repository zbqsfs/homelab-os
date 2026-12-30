// Package trial samples passive local counters for a bounded trial or an
// explicitly requested service. It never changes global settings.
package trial

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const Group = "/sys/fs/cgroup/homelab-observe"

// Limits is shared by the one-time setup and the read-only sampling path.
func Limits() [][2]string {
	return [][2]string{
		{"memory.max", "536870912"}, {"memory.high", "402653184"},
		{"cpu.max", "30000 20000"}, {"cpu.weight", "25"},
		{"pids.max", "512"}, {"memory.oom.group", "1"},
	}
}

func checkLimits(dir string) error {
	for _, setting := range Limits() {
		raw, err := os.ReadFile(filepath.Join(dir, setting[0]))
		if err != nil || strings.TrimSpace(string(raw)) != setting[1] {
			return fmt.Errorf("missing or changed cgroup limit: %s", setting[0])
		}
	}
	return nil
}

type sample struct {
	at                     time.Time
	total, busy, cpu, oom  uint64
	memory, rss, throttled uint64
}
type Report struct {
	Time      int64    `json:"time"`
	Phase     string   `json:"phase"`
	Elapsed   int64    `json:"elapsedSeconds"`
	ElapsedNS int64    `json:"elapsedNanos"`
	HostCPU   *float64 `json:"hostCPUPercent,omitempty"`
	Available uint64   `json:"availableKiB"`
	Free      float64  `json:"freePercent"`
	RSS       uint64   `json:"rssKiB,omitempty"`
	Memory    uint64   `json:"groupBytes,omitempty"`
	Throttled uint64   `json:"throttledUsec,omitempty"`
	CPU       *float64 `json:"singleCorePercent,omitempty"`
	History   uint64   `json:"dbWalShmBytes,omitempty"`
	Stop      string   `json:"stop,omitempty"`
}
type monitor struct {
	start            time.Time
	last             sample
	highCPU, highRSS time.Duration
}

func field(path, key string) (uint64, error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		for s := range strings.SplitSeq(string(raw), "\n") {
			f := strings.Fields(s)
			if len(f) > 1 && f[0] == key {
				return strconv.ParseUint(f[1], 10, 64)
			}
		}
	}
	return 0, fmt.Errorf("missing resource counter %s", key)
}
func host() (total, busy uint64, err error) {
	raw, e := os.ReadFile("/proc/stat")
	if e != nil {
		return 0, 0, e
	}
	line, _, _ := strings.Cut(string(raw), "\n")
	f := strings.Fields(line)
	if len(f) < 9 || f[0] != "cpu" {
		return 0, 0, errors.New("invalid CPU stats")
	}
	for i, s := range f[1:9] {
		x, e := strconv.ParseUint(s, 10, 64)
		if e != nil {
			return 0, 0, e
		}
		total += x
		if i != 3 && i != 4 {
			busy += x
		}
	}
	return
}
func measure(dir string, live, running bool) (sample, Report, error) {
	var r Report
	s := sample{at: time.Now()}
	r.Time = s.at.UnixMilli()
	r.Phase = "baseline"
	s.total, s.busy, _ = host()
	r.Available, _ = field("/proc/meminfo", "MemAvailable:")
	var stat unix.Statfs_t
	if s.total == 0 || r.Available == 0 || unix.Statfs(dir, &stat) != nil || stat.Blocks == 0 || stat.Bavail > stat.Blocks {
		return s, r, errors.New("host counters unavailable")
	}
	r.Free = 100 * float64(stat.Bavail) / float64(stat.Blocks)
	if live {
		r.Phase = "trial"
		if raw, e := os.ReadFile("/proc/self/cgroup"); e != nil || strings.TrimSpace(string(raw)) != "0::/homelab-observe" {
			return s, r, errors.New("observer outside its dedicated group")
		}
		if err := checkLimits(Group); err != nil {
			return s, r, err
		}
		for _, c := range []struct {
			p, k string
			v    *uint64
		}{
			{Group + "/cpu.stat", "usage_usec", &s.cpu}, {Group + "/cpu.stat", "throttled_usec", &s.throttled},
			{Group + "/memory.events", "oom", &s.oom}, {"/proc/self/status", "VmRSS:", &s.rss},
		} {
			v, e := field(c.p, c.k)
			if e != nil {
				return s, r, e
			}
			*c.v = v
		}
		raw, e := os.ReadFile(Group + "/memory.current")
		if e != nil {
			return s, r, e
		}
		s.memory, e = strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
		if e != nil {
			return s, r, e
		}
		r.RSS = s.rss
		r.Memory = s.memory
		r.Throttled = s.throttled
		if s.rss == 0 || running && s.memory == 0 {
			return s, r, errors.New("empty memory counters")
		}
		r.History, e = historySize(dir, running)
		if e != nil {
			return s, r, e
		}
	}
	return s, r, nil
}

// The main database may not exist before openHistory, but once the trial
// has started a missing or empty main file must not look like a quiet disk.
func historySize(dir string, running bool) (uint64, error) {
	var size uint64
	for _, suffix := range []string{"", "-wal", "-shm"} {
		fi, err := os.Lstat(filepath.Join(dir, "history.db"+suffix))
		required := running && suffix == ""
		if os.IsNotExist(err) && !required {
			continue
		}
		if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0077 != 0 || required && fi.Size() == 0 {
			return 0, errors.New("missing or invalid history file")
		}
		size += uint64(fi.Size())
	}
	return size, nil
}

func (m *monitor) evaluate(s sample, r *Report) {
	prev := m.last
	m.last = s
	r.ElapsedNS = s.at.Sub(m.start).Nanoseconds()
	r.Elapsed = r.ElapsedNS / int64(time.Second)
	if r.Free < 20 {
		r.Stop = "disk-below-20-percent"
		return
	}
	if prev.at.IsZero() {
		return
	}
	dt := s.at.Sub(prev.at)
	if dt < time.Microsecond || dt > 90*time.Second || s.total <= prev.total || s.busy < prev.busy || s.busy-prev.busy > s.total-prev.total ||
		s.cpu < prev.cpu || s.oom < prev.oom || s.throttled < prev.throttled {
		r.Stop = "counter-gap"
		return
	}
	hostCPU := 100 * float64(s.busy-prev.busy) / float64(s.total-prev.total)
	r.HostCPU = &hostCPU
	if r.Phase != "trial" && r.Phase != "service" {
		return
	}
	percent := 100 * float64(s.cpu-prev.cpu) / float64(dt.Microseconds())
	r.CPU = &percent
	if percent > 15 {
		m.highCPU += dt
	} else {
		m.highCPU = 0
	}
	if s.rss > 300*1024 && prev.rss > 300*1024 {
		m.highRSS += dt
	} else {
		m.highRSS = 0
	}
	switch {
	case s.oom > prev.oom:
		r.Stop = "group-oom"
	case m.highCPU >= 5*time.Minute:
		r.Stop = "cpu-above-15-percent"
	case m.highRSS >= time.Minute:
		r.Stop = "rss-above-300-MiB"
	}
}

// Check verifies the group and the reserve before opening a listener or
// creating a database. Watch repeats the same checks throughout the trial.
func Check(ctx context.Context, dir string) error {
	_, r, e := readCounters(ctx, func() (sample, Report, error) { return measure(dir, true, false) })
	if e != nil {
		return e
	}
	if r.Free < 20 {
		return errors.New("disk-below-20-percent")
	}
	return nil
}

var errSlowOutput = errors.New("trial report output timed out")

// One worker per watch, no backlog or per-sample goroutines. An arbitrary
// io.Writer cannot be interrupted. If a write is stuck, the caller can exit
// immediately and the worker exits when that one Write eventually returns.
type reporter struct {
	lines  chan []byte
	result chan error
}

func newReporter(out io.Writer) reporter {
	r := reporter{lines: make(chan []byte), result: make(chan error, 1)}
	go func() {
		defer func() {
			if recover() != nil {
				r.result <- errors.New("trial report output failed")
			}
		}()
		for line := range r.lines {
			n, err := out.Write(line)
			if err == nil && n != len(line) {
				err = io.ErrShortWrite
			}
			r.result <- err
			if err != nil {
				return
			}
		}
	}()
	return r
}

func (r reporter) send(ctx context.Context, report any) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	line, err := json.Marshal(report)
	if err != nil {
		return err
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errSlowOutput
	case r.lines <- append(line, '\n'):
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errSlowOutput
	case err := <-r.result:
		if err != nil {
			return err
		}
		return ctx.Err()
	}
}

// Watch runs for a finite period. A missing counter or a stalled output
// stops the trial. Output contains no addresses or service names.
func Watch(ctx context.Context, dir string, live bool, duration time.Duration, out io.Writer) error {
	return watch(ctx, duration, out, func() (sample, Report, error) { return measure(dir, live, true) })
}

// WatchService is exclusively for the installed, supervised observer. It
// always reads live group counters. Unlike chaining bounded trials, it never
// resets baselines, accumulated high usage or pending stop conditions.
func WatchService(ctx context.Context, dir string, out io.Writer) error {
	return watchLoop(ctx, 0, out, func() (sample, Report, error) { return measure(dir, true, true) })
}

type reading struct {
	s   sample
	r   Report
	err error
}

// The filesystem may stall in statfs or lstat. Allow only one outstanding
// read, and stop the watch (no retry) on cancellation or a missed deadline.
func readCounters(ctx context.Context, read func() (sample, Report, error)) (sample, Report, error) {
	result := make(chan reading, 1)
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	go func() {
		defer func() {
			if recover() != nil {
				result <- reading{err: errors.New("trial counter read failed")}
			}
		}()
		s, r, err := read()
		result <- reading{s, r, err}
	}()
	select {
	case <-ctx.Done():
		return sample{}, Report{}, ctx.Err()
	case <-timer.C:
		return sample{}, Report{}, errors.New("trial counter read timed out")
	case x := <-result:
		return x.s, x.r, x.err
	}
}

func watch(ctx context.Context, duration time.Duration, out io.Writer, read func() (sample, Report, error)) error {
	if duration <= 0 || duration > 72*time.Hour {
		return errors.New("duration outside 0..72h")
	}
	ctx, cancel := context.WithTimeout(ctx, duration+5*time.Second)
	defer cancel()
	return watchLoop(ctx, duration, out, read)
}

// Only the service entry point may select an unbounded interval.
func watchLoop(ctx context.Context, duration time.Duration, out io.Writer, read func() (sample, Report, error)) error {
	var m monitor
	reports := newReporter(out)
	defer close(reports.lines)
	// One absolute schedule, including the deadline itself. A separate
	// expiration timer could win against the last tick and miss a final OOM.
	for due := time.Duration(0); ; {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if due > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Until(m.start.Add(due))):
			}
		}
		s, r, err := readCounters(ctx, read)
		if err != nil {
			return err
		}
		if due == 0 {
			m.start = s.at
		}
		if duration == 0 {
			r.Phase = "service"
		}
		m.evaluate(s, &r)
		if s.at.Sub(m.start) > due+5*time.Second {
			r.Stop = "counter-gap"
		}
		err = reports.send(ctx, r)
		if r.Stop != "" {
			return errors.Join(errors.New(r.Stop), err)
		}
		if err != nil {
			return err
		}
		if duration > 0 && due == duration {
			return reports.send(ctx, map[string]any{"phase": r.Phase, "finished": true, "seconds": int64(time.Since(m.start) / time.Second)})
		}
		due += 30 * time.Second
		if duration > 0 {
			due = min(due, duration)
		}
	}
}
