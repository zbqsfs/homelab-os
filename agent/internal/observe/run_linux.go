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

func (p *Profile) ready() error {
	m := p.Site.StorageMounts
	if p.DataDir != m.RouterDataDir {
		return errors.New("configured data path mismatch")
	}
	for _, marker := range []string{".homelab-lifecycle/pending.json", ".homelab-cleanup.json"} {
		if _, err := os.Lstat(filepath.Join(m.PrimaryMount, marker)); !os.IsNotExist(err) {
			return errors.New("unfinished installation or inaccessible lifecycle journal")
		}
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
	for _, setting := range append(trial.Limits(), [2]string{"cgroup.procs", strconv.Itoa(os.Getpid())}) {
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
func (p *Profile) serve(ctx context.Context, addr, dist, mihomoURL string, duration time.Duration) (err error) {
	if ctx.Err() != nil {
		return ctx.Err()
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
	locked, lockErr := volume.Stat()
	mounted, mountErr := os.Stat(p.Site.StorageMounts.PrimaryMount)
	if lockErr != nil || mountErr != nil || !os.SameFile(locked, mounted) {
		return errors.New("observer mount changed before startup")
	}
	if !p.unchanged() {
		return errors.New("configuration changed before startup")
	}
	if err = lifecycle.CheckLaunch(p.Site.StorageMounts.PrimaryMount, p.DataDir, p.Site.StorageMounts.PrimaryBlock, p.Mode); err != nil {
		return err
	}
	if duration == 0 {
		if err = lifecycle.CheckBootRegistration(p.Site.StorageMounts.PrimaryMount, p.Site.StorageMounts.PrimaryBlock); err != nil {
			return err
		}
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
	fetch := rd.fetch
	if duration == 0 {
		p, fetch, err = p.withCollector(fetch)
		if err != nil {
			return err
		}
	}
	if err = budget(trial.Group); err != nil {
		return err
	}
	if err = trial.Check(ctx, p.DataDir); err != nil {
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
	if ctx.Err() != nil {
		return ctx.Err()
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
	db := h.db
	defer func() {
		err = errors.Join(err, db.Close())
		if err == nil && !(duration == 0 && ctx.Err() == context.Canceled) {
			err = ctx.Err()
		}
	}()
	engine := newEngine(p, h)
	serverCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	srv := http.Server{Handler: handler(engine, static.FS()), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 35 * time.Second, IdleTimeout: 40 * time.Second, MaxHeaderBytes: 16384, BaseContext: func(net.Listener) context.Context { return serverCtx }}
	stopped := shutdownOnCancel(serverCtx, &srv, 5*time.Second)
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
		if duration == 0 {
			watched <- trial.WatchService(serverCtx, p.DataDir, os.Stdout)
		} else {
			watched <- trial.Watch(serverCtx, p.DataDir, true, duration, os.Stdout)
		}
		cancel()
	}()
	err = engine.run(serverCtx, fetch)
	cancel()
	shutdownErr := <-stopped
	err = errors.Join(err, monitorResult(ctx, duration, <-watched), shutdownErr)
	if e := <-done; !errors.Is(e, http.ErrServerClosed) {
		err = errors.Join(err, e)
	}
	// After a forced close a handler may still own the history.
	if shutdownErr == nil && h.dirty && !engine.storageError {
		err = errors.Join(err, h.flush(time.Now().UnixMilli()))
	}
	return err
}

// A service stopped by its supervisor can exit successfully. A cancellation
// initiated by another worker, an output error or a deadline is still a fault.
func monitorResult(parent context.Context, duration time.Duration, err error) error {
	if duration == 0 && parent.Err() == context.Canceled && err == context.Canceled {
		return nil
	}
	return err
}

// Stop accepting requests even if the engine is still draining collectors.
func shutdownOnCancel(ctx context.Context, srv *http.Server, grace time.Duration) <-chan error {
	stopped := make(chan error, 1)
	context.AfterFunc(ctx, func() {
		shutdown, stop := context.WithTimeout(context.Background(), grace)
		defer stop()
		err := srv.Shutdown(shutdown)
		if err != nil {
			err = errors.Join(err, srv.Close())
		}
		stopped <- err
	})
	return stopped
}
