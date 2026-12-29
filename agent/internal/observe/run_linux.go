package observe

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
	"homelab-agent/internal/lifecycle"
	"homelab-agent/internal/trial"
)

func pending(dir string) error {
	for _, name := range []string{"/etc/homelab-safeops/pending.json", filepath.Join(dir, "nikki-mixin.pending-rollback.yaml"), "/etc/init.d/homelab-agent", "/etc/init.d/homelab-guardian"} {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			return errors.New("legacy service or recovery pending: require independent review")
		}
	}
	return nil
}
func (p *Profile) ready() error {
	m := p.Site.StorageMounts
	if p.DataDir != m.RouterDataDir {
		return errors.New("configured data path mismatch")
	}
	if _, err := os.Lstat(filepath.Join(m.PrimaryMount, ".homelab-lifecycle", "pending.json")); !os.IsNotExist(err) {
		return errors.New("unfinished installation or inaccessible lifecycle journal")
	}
	if err := pending(p.DataDir); err != nil {
		return err
	}
	return lifecycle.CheckVolume(p.DataDir, m.PrimaryMount, m.PrimaryBlock, 128<<20)
}

// The service only joins an empty dedicated group. No global controller,
// networking, sysctl, or system boot settings are changed.
func budget(dir string) error {
	if err := lifecycle.CheckControllers(); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0755); err != nil && !os.IsExist(err) {
		return err
	}
	if err := lifecycle.CheckIdleGroup(dir); err != nil {
		return err
	}
	for _, setting := range [][2]string{{"memory.max", "536870912"}, {"memory.high", "402653184"}, {"cpu.max", "30000 20000"}, {"cpu.weight", "25"}, {"pids.max", "512"}, {"memory.oom.group", "1"}, {"cgroup.procs", strconv.Itoa(os.Getpid())}} {
		path := filepath.Join(dir, setting[0])
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		_, err = f.WriteString(setting[1] + "\n")
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			return errors.New("cannot set cgroup limit")
		}
		raw, err := os.ReadFile(path)
		if err != nil || strings.TrimSpace(string(raw)) != setting[1] {
			return fmt.Errorf("failed to verify %s", setting[0])
		}
	}
	runtime.GOMAXPROCS(2)
	return nil
}
func (p *Profile) Serve(ctx context.Context, addr, dist, mihomoURL string) error {
	return p.ServeTrial(ctx, addr, dist, mihomoURL, 24*time.Hour)
}
func (p *Profile) ServeTrial(ctx context.Context, addr, dist, mihomoURL string, duration time.Duration) error {
	if duration <= 0 || duration > 72*time.Hour {
		return errors.New("trial duration must be positive and at most 72h")
	}
	if addr != "127.0.0.1:4180" || dist != filepath.Join(p.DataDir, "dist") {
		return errors.New("expected loopback:4180 and configured dist")
	}
	volume, err := os.Open(p.Site.StorageMounts.PrimaryMount)
	if err != nil {
		return err
	}
	defer volume.Close()
	if unix.Flock(int(volume.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		return errors.New("volume transaction in progress")
	}
	if e := p.ready(); e != nil {
		return e
	}
	if !p.unchanged() {
		return errors.New("configuration changed before startup")
	}
	if err = lifecycle.CheckLaunch(p.Site.StorageMounts.PrimaryMount, p.DataDir, p.Site.StorageMounts.PrimaryBlock); err != nil {
		return err
	}
	raw, err := privateFile(p.DataDir, "auth.json")
	if err != nil {
		return err
	}
	if _, err = checkAuth(raw); err != nil {
		return err
	}
	rd, err := newReader(mihomoURL)
	if err != nil {
		return err
	}
	if err = budget("/sys/fs/cgroup/homelab-observe"); err != nil {
		return err
	}
	if err = trial.Check(p.DataDir); err != nil {
		return err
	}
	static, err := staticRoot(dist)
	if err != nil {
		return err
	}
	defer static.Close()
	if _, err = static.Stat("index.html"); err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	h, err := openHistory(p.DataDir, p.RetentionDays, p.ready, time.Now())
	if err != nil {
		return err
	}
	defer h.db.Close()
	engine := newEngine(p, h)
	serverCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	srv := http.Server{Handler: handler(engine, static.FS()), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 35 * time.Second, IdleTimeout: 40 * time.Second, MaxHeaderBytes: 16384, BaseContext: func(net.Listener) context.Context { return serverCtx }}
	done := make(chan error, 1)
	go func() {
		defer func() {
			if recover() != nil {
				done <- errors.New("server failed")
			}
			cancel()
		}()
		done <- srv.Serve(listener)
	}()
	watched := make(chan error, 1)
	go func() {
		defer func() {
			if recover() != nil {
				watched <- errors.New("resource monitoring failed")
				cancel()
			}
		}()
		watched <- trial.Watch(serverCtx, p.DataDir, true, duration, os.Stdout)
		cancel()
	}()
	err = engine.run(serverCtx, rd.fetch)
	cancel()
	err = errors.Join(err, <-watched)
	shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if srv.Shutdown(shutdown) != nil {
		srv.Close()
	}
	if e := <-done; err == nil && !errors.Is(e, http.ErrServerClosed) {
		err = e
	}
	if h.dirty && !engine.storageError {
		err = errors.Join(err, h.flush(time.Now().UnixMilli()))
	}
	return err
}
