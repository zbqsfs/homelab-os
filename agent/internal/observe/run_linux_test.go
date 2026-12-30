package observe

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTrialCanceledBeforeStartup(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := (&Profile{}).ServeTrial(ctx, "", "", "", time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected a canceled run, got %v", err)
	}
}

func TestTrialShutdownWhileHandlerBusy(t *testing.T) {
	for _, mode := range []string{"drained", "forced"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			hold, release := context.WithCancel(t.Context())
			defer release()
			entered := make(chan struct{})
			srv := &http.Server{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				close(entered)
				<-hold.Done()
			})}
			defer srv.Close()
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			must(t, err)
			defer listener.Close()
			grace := 5 * time.Second
			if mode == "forced" {
				grace = 50 * time.Millisecond
			}
			stopped := shutdownOnCancel(ctx, srv, grace)
			done := make(chan error, 1)
			go func() { done <- srv.Serve(listener) }()
			conn, err := net.DialTimeout("tcp4", listener.Addr().String(), time.Second)
			must(t, err)
			defer conn.Close()
			_, err = io.WriteString(conn, "GET / HTTP/1.0\r\n\r\n")
			must(t, err)
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				t.Fatal("request never started")
			}
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, http.ErrServerClosed) {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("listener remained open while draining")
			}
			var want error
			if mode == "drained" {
				release()
			} else {
				want = context.DeadlineExceeded
			}
			select {
			case err := <-stopped:
				if !errors.Is(err, want) {
					t.Fatalf("shutdown error = %v, want %v", err, want)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("shutdown did not finish")
			}
		})
	}
}

func TestServiceEntryRestrictions(t *testing.T) {
	const addr = "127.0.0.1:4180"
	const dir = "/mnt/hl-data/apps/hl-home"
	const dist = dir + "/dist"
	p := &Profile{Mode: "observe", DataDir: dir}
	p.Site.StorageMounts.PrimaryMount = "/mnt/hl-data"
	for _, change := range []func(*Profile){
		func(p *Profile) { p.Mode = "probe" },
		func(p *Profile) { p.Mode = "control" },
		func(p *Profile) { p.Probes = &Probes{LAN: true} },
		func(p *Profile) { p.Site.StorageMounts.PrimaryMount = "/mnt/other" },
		func(p *Profile) { p.DataDir = "/mnt/hl-data/other" },
	} {
		other := *p
		change(&other)
		err := other.ServeService(t.Context(), addr, dist, "")
		if err == nil || err.Error() != "service requires an installed household observe profile" {
			t.Fatal("accepted unsupported service profile", err)
		}
	}
	for _, c := range [][2]string{{"0.0.0.0:4180", dist}, {addr, "/tmp"}} {
		if err := p.ServeService(t.Context(), c[0], c[1], ""); err == nil || err.Error() != "expected loopback:4180 and configured dist" {
			t.Fatal("invalid service entry", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := p.ServeService(ctx, addr, dist, ""); err != context.Canceled {
		t.Fatal("early signal must not report successful startup", err)
	}
	for _, d := range []time.Duration{0, -time.Second, 72*time.Hour + time.Nanosecond} {
		if err := p.ServeTrial(t.Context(), addr, dist, "", d); err == nil || err.Error() != "trial duration must be positive and at most 72h" {
			t.Fatal("invalid bounded trial", err)
		}
	}
}

func TestServiceMonitorExit(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	if err := monitorResult(ctx, 0, context.Canceled); err != context.Canceled {
		t.Fatal("unexpected internal cancellation suppressed")
	}
	cancel()
	if err := monitorResult(ctx, 0, context.Canceled); err != nil {
		t.Fatal("clean stop failed", err)
	}
	if err := monitorResult(ctx, time.Hour, context.Canceled); err != context.Canceled {
		t.Fatal("trial stop lost cancellation")
	}
	for _, err := range []error{context.DeadlineExceeded, io.ErrClosedPipe, errors.Join(context.Canceled, io.ErrClosedPipe)} {
		if monitorResult(ctx, 0, err) != err {
			t.Fatal("service failure masked by simultaneous stop", err)
		}
	}
}

func TestServiceJournalMarkers(t *testing.T) {
	for _, marker := range []string{".homelab-lifecycle/pending.json", ".homelab-cleanup.json"} {
		root := t.TempDir()
		p := &Profile{DataDir: filepath.Join(root, "data")}
		p.Site.StorageMounts.PrimaryMount = root
		p.Site.StorageMounts.RouterDataDir = p.DataDir
		path := filepath.Join(root, marker)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("missing", path); err != nil {
			t.Fatal(err)
		}
		if err := p.ready(); err == nil || err.Error() != "unfinished installation or inaccessible lifecycle journal" {
			t.Fatal("failed to reject journal marker", err)
		}
		if _, err := os.Lstat(p.DataDir); !os.IsNotExist(err) {
			t.Fatal("ready check created data")
		}
	}
}
