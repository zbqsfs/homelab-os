// Command hl-rescue arms one already reviewed undo transaction, independent
// of the main web server. It cannot create plans or choose another target.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sync/atomic"
	"syscall"
	"time"

	"homelab-agent/internal/actions"
)

var denied = errors.New("expected one unexpired undo plan, a private address pair and dedicated certificates")

type gate struct {
	source, host string
	client       *x509.Certificate
	plan         actions.Plan
	used         atomic.Bool
	undo         func(context.Context) error
	done         chan error
}

func (g *gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || peer != g.source || r.Host != g.host || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.PeerCertificates) == 0 ||
		!g.client.Equal(r.TLS.PeerCertificates[0]) || r.Method != "POST" || r.RequestURI != "/undo" || r.ContentLength != 0 ||
		len(r.Header.Values("X-HL-Undo")) != 1 || r.Header.Get("X-HL-Undo") != g.plan.Token ||
		r.Header.Get("Origin") != "" || r.Header.Get("Forwarded") != "" || r.Header.Get("X-Forwarded-For") != "" ||
		!time.Now().Before(g.plan.Expires) || !g.used.CompareAndSwap(false, true) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	// Client disconnect is not proof of failure. Finish the single, bounded
	// readback instead of submitting a second change.
	ctx, stop := context.WithDeadline(context.Background(), g.plan.Expires)
	defer stop()
	err = g.undo(ctx)
	if err != nil {
		w.WriteHeader(http.StatusConflict)
	} else {
		w.WriteHeader(http.StatusNoContent)
	}
	g.done <- err
}
func private(s string) bool {
	a, e := netip.ParseAddr(s)
	return e == nil && a.Is4() && a.IsPrivate() && a.String() == s
}
func certificate(dir, name string) ([]byte, error) {
	p := filepath.Join(dir, name)
	st, e := os.Lstat(p)
	if e != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 || st.Size() > 64<<10 || st.Sys().(*syscall.Stat_t).Nlink != 1 || int(st.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return nil, denied
	}
	return os.ReadFile(p)
}
func loadTLS(dir string) (*tls.Config, *x509.Certificate, error) {
	cert, e := certificate(dir, "server.crt")
	if e != nil {
		return nil, nil, denied
	}
	key, e := certificate(dir, "server.key")
	if e != nil {
		return nil, nil, denied
	}
	pair, e := tls.X509KeyPair(cert, key)
	if e != nil {
		return nil, nil, denied
	}
	raw, e := certificate(dir, "client.crt")
	if e != nil {
		return nil, nil, denied
	}
	block, tail := pem.Decode(raw)
	if block == nil || block.Type != "CERTIFICATE" || len(bytes.TrimSpace(tail)) != 0 {
		return nil, nil, denied
	}
	client, e := x509.ParseCertificate(block.Bytes)
	if e != nil || client.IsCA {
		return nil, nil, denied
	}
	pool := x509.NewCertPool()
	pool.AddCert(client)
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool}, client, nil
}
func serveRescue(ctx context.Context, dir, bind, client, arm string) error {
	if !private(bind) || !private(client) || client == bind || !regexp.MustCompile("^[a-f0-9]{32}$").MatchString(arm) {
		return denied
	}
	report, e := actions.Run(ctx, actions.Request{Dir: dir, Op: "audit"})
	if e != nil {
		return e
	}
	j := report.(actions.Journal)
	p := j.Plan
	if p == nil || p.Operation != "undo-plan" || p.Parent == "" || p.Token != arm || j.Pending != nil || time.Now().Before(p.Created) || time.Until(p.Expires) <= 0 || time.Until(p.Expires) > 2*time.Minute {
		return denied
	}
	conf, pinned, e := loadTLS(dir)
	if e != nil {
		return e
	}
	if conf.Certificates[0].Leaf == nil || conf.Certificates[0].Leaf.VerifyHostname(bind) != nil {
		return denied
	}
	g := &gate{source: client, host: bind + ":4443", client: pinned, plan: *p, done: make(chan error, 1)}
	g.undo = func(c context.Context) error {
		_, e := actions.Run(c, actions.Request{Dir: dir, Op: "apply", Confirm: p.Token, Target: p.Target, Value: p.After})
		return e
	}
	l, e := net.Listen("tcp4", g.host)
	if e != nil {
		return e
	}
	defer l.Close()
	srv := http.Server{Handler: g, TLSConfig: conf, MaxHeaderBytes: 4096, ReadTimeout: 4 * time.Second, WriteTimeout: 75 * time.Second, IdleTimeout: 5 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	finished := make(chan error, 1)
	go func() {
		defer func() {
			if recover() != nil {
				finished <- errors.New("rescue listener stopped")
			}
		}()
		finished <- srv.Serve(tls.NewListener(l, conf))
	}()
	deadline := time.NewTimer(time.Until(p.Expires))
	defer deadline.Stop()
	select {
	case e = <-g.done:
	case e = <-finished:
		return e
	case <-ctx.Done():
		e = ctx.Err()
	case <-deadline.C:
		e = errors.New("undo authorization expired")
	}
	stop, cancel := context.WithTimeout(context.Background(), 75*time.Second)
	defer cancel()
	if err := srv.Shutdown(stop); err != nil {
		return err
	}
	return e
}
func main() {
	dir := flag.String("dir", "", "private plan and certificate directory")
	bind := flag.String("bind", "", "dedicated private IPv4")
	from := flag.String("from", "", "one approved management IPv4")
	arm := flag.String("arm", "", "reviewed undo token")
	flag.Parse()
	if flag.NArg() != 0 {
		log.Fatal(denied)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := serveRescue(ctx, *dir, *bind, *from, *arm); err != nil {
		log.Fatal(err)
	}
}
