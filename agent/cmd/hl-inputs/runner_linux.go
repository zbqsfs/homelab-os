// Direct GET publisher. It has no stdin mode and creates no services.
package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"homelab-agent/cmd/hl-inputs/publisher"

	"golang.org/x/sys/unix"
)

type credentials struct {
	endpoint   endpoint
	interval   int
	ca, ticket string
	generation [32]byte
}

func (d *diskStore) auth(group string) (credentials, error) {
	var a credentials
	raw, st, e := publisher.Regular(d.FD, "endpoint.json", 1024)
	s, e2 := decodeSettings(raw)
	if e != nil || e2 != nil || s.groups[group].trust == "" {
		return a, invalid
	}
	h := sha256.New()
	h.Write(raw)
	stamp := func(x unix.Stat_t) { fmt.Fprintf(h, "/%d/%d/%d/%d", x.Dev, x.Ino, x.Ctim.Sec, x.Ctim.Nsec) }
	stamp(st)
	a.interval = s.interval
	a.endpoint = s.groups[group]
	if a.endpoint.trust == "private" {
		raw, st, e = publisher.Regular(d.FD, group+".pem", 16384)
		if e != nil {
			return a, invalid
		}
		a.ca = string(raw)
		stamp(st)
	}
	if group != "home" {
		raw, st, e = publisher.Regular(d.FD, group+".ticket", 48)
		if e != nil || !validTicket(string(raw)) {
			return a, invalid
		}
		a.ticket = string(raw)
		clear(raw)
		stamp(st)
	}
	a.generation = [32]byte(h.Sum(nil))
	return a, nil
}

func (d *diskStore) source(routeID string, dial dialFunc) (source, error) {
	r, e := target(routeID)
	if e != nil {
		return source{}, invalid
	}
	a, e := d.auth(r.group)
	if e != nil {
		return source{}, invalid
	}
	r.endpoint = a.endpoint
	roots, e := pool(a.ca)
	if e != nil || roots == nil || len(roots.Subjects()) == 0 {
		return source{}, invalid
	}
	bound := map[string]binding{}
	for _, id := range ids(routeID) {
		b, e := d.bind(id)
		if e != nil {
			return source{}, invalid
		}
		bound[id] = b
	}
	valid := func() bool {
		next, e := d.auth(r.group)
		if e != nil || next != a {
			return false
		}
		for id, b := range bound {
			if v, e := d.bind(id); e != nil || b != v {
				return false
			}
		}
		return true
	}
	return source{
		routeID:  routeID,
		c:        client{route: r, roots: roots, ticket: a.ticket, dial: dial},
		interval: time.Duration(a.interval) * time.Second,
		valid:    valid,
		put:      func(id string, b []byte) error { return d.publish(id, bound[id], b, valid) },
		drop:     func(id string) error { return d.withdraw(id, public(bound[id].seed)) },
	}, nil
}

// If startup fails before any worker can take responsibility for its views,
// withdraw only files proven to have been signed by our own local seeds.
func (d *diskStore) withdrawInactive(groups map[string]endpoint) error {
	var err error
	for _, routeID := range routes {
		r, _ := target(routeID)
		if _, enabled := groups[r.group]; enabled {
			continue
		}
		for _, id := range ids(routeID) {
			seed, e := d.seed(id)
			if e == nil && d.withdraw(id, public(seed)) != nil {
				err = invalid
			}
			clear(seed[:])
		}
	}
	return err
}

var routes = []string{"ips", "nav", "status", "pve", "nas"}

func run(args []string) error {
	if len(args) == 0 {
		return invalid
	}
	op := args[0]
	if len(args) == 2 && ttl[args[1]] != 0 {
		d, e := openDisk(op)
		if e != nil {
			return invalid
		}
		defer d.Close()
		return keyCommand(d, op, args[1])
	}
	if len(args) != 1 || op != "check" && op != "once" && op != "run" {
		return invalid
	}
	d, e := openDisk(op)
	if e != nil {
		return invalid
	}
	defer d.Close()
	started := false
	defer func() {
		if op != "check" && !started {
			_ = d.withdrawInactive(nil)
		}
	}()
	raw, _, e := publisher.Regular(d.FD, "endpoint.json", 1024)
	cfg, e2 := decodeSettings(raw)
	if e != nil || e2 != nil {
		return invalid
	}
	if len(cfg.groups) == 0 {
		if op == "check" {
			fmt.Println("disabled")
			return nil
		}
		return invalid
	}
	dialer := net.Dialer{Timeout: 4 * time.Second, KeepAlive: -1}
	sources := []source{}
	for _, routeID := range routes {
		r, _ := target(routeID)
		if cfg.groups[r.group].trust == "" {
			continue
		}
		s, e := d.source(routeID, dialer.DialContext)
		if e != nil || !s.valid() || s.c.route.endpoint != cfg.groups[r.group] || s.interval != time.Duration(cfg.interval)*time.Second {
			return invalid
		}
		for _, prev := range sources {
			if s.c.ticket != "" && s.c.ticket == prev.c.ticket {
				return invalid
			}
		}
		sources = append(sources, s)
	}
	if op == "check" {
		fmt.Println("enabled", len(sources))
		return nil
	}
	if d.withdrawInactive(cfg.groups) != nil {
		return invalid
	}
	started = true
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	var wg sync.WaitGroup
	failed := make(chan string, len(sources))
	for _, s := range sources {
		wg.Add(1)
		go func(s source) {
			defer wg.Done()
			defer func() {
				if recover() != nil {
					failed <- s.routeID
				}
			}()
			if e := s.poll(ctx, op == "run", time.Second); e != nil {
				fmt.Fprintln(os.Stderr, "unavailable", s.routeID)
				failed <- s.routeID
			}
		}(s)
	}
	wg.Wait()
	if len(failed) > 0 {
		return invalid
	}
	return nil
}
func main() { start(run) }
