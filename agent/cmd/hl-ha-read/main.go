// Command hl-ha-read publishes the minimum HA projection over a machine-bound
// filesystem channel. No arguments can specify a credential or destination.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"
)

type store interface {
	close()
	create(string, []byte) error
	secret(string, int) ([]byte, error)
	load() (identity, error)
	put(identity, []byte) error
	remove(ed25519.PublicKey) error
}

func readSeed(s store) ([32]byte, error) {
	b, e := s.secret("ha.seed", 32)
	defer clear(b)
	if e != nil || len(b) != 32 || [32]byte(b) == [32]byte{} {
		return [32]byte{}, refused
	}
	return [32]byte(b), nil
}

func provision(s store, op string) (string, error) {
	switch op {
	case "init", "ticket-init":
		var entropy [32]byte
		defer clear(entropy[:])
		if _, err := rand.Read(entropy[:]); err != nil {
			return "", refused
		}
		if op == "ticket-init" {
			ticket := []byte(newTicket(entropy[:]))
			defer clear(ticket)
			return hash(ticket), s.create("ticket", ticket)
		}
		id := identity{key: entropy}
		defer clear(id.key[:])
		return hex.EncodeToString(id.public()), s.create("ha.seed", entropy[:])
	case "ticket-digest":
		ticket, err := s.secret("ticket", 49)
		defer clear(ticket)
		if err != nil || !ticketOK(string(ticket)) {
			return "", refused
		}
		return hash(ticket), nil
	case "public", "withdraw":
		key, err := readSeed(s)
		if err != nil {
			return "", refused
		}
		id := identity{key: key}
		clear(key[:])
		defer clear(id.key[:])
		if op == "withdraw" {
			return "OK", s.remove(id.public())
		}
		return hex.EncodeToString(id.public()), nil
	}
	return "", refused
}

func run(ctx context.Context, s store, op string, dial dialer) (err error) {
	id, err := s.load()
	if err != nil {
		return refused
	}
	defer clear(id.key[:])
	if _, err := trust(id.roots, time.Now()); err != nil || !id.server.active() || !ticketOK(id.token) {
		return refused
	}
	if op == "check" {
		return nil
	}
	if op != "run" && op != "once" {
		return refused
	}
	key := id.public()
	defer func() {
		if op == "run" || err != nil {
			if e := s.remove(key); e != nil {
				err = refused
			}
		}
	}()
	current := func() bool {
		next, e := s.load()
		defer clear(next.key[:])
		return e == nil && next == id
	}
	// Abort even in-flight reads when the manifest or a credential changes.
	child, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if recover() != nil {
				cancel()
			}
		}()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-child.Done():
				return
			case <-ticker.C:
				if !current() {
					cancel()
					return
				}
			}
		}
	}()
	defer func() { cancel(); <-done }()
	for {
		if child.Err() != nil || !current() {
			return refused
		}
		data, e := id.request(child, dial)
		if ctx.Err() != nil && op == "run" {
			return nil
		}
		if child.Err() != nil || !current() {
			return refused
		}
		switch e {
		case nil:
			if s.put(id, data) != nil {
				return refused
			}
			if op == "once" {
				return nil
			}
		case temporary:
			if op == "once" || s.remove(key) != nil {
				return refused
			}
		default:
			return refused
		}
		select {
		case <-child.Done():
			if ctx.Err() != nil {
				return nil
			}
			return refused
		case <-time.After(time.Duration(id.server.Interval) * time.Second):
		}
	}
}

func dispatch(op string) (string, error) {
	s, err := openStore(op)
	if err != nil {
		return "", refused
	}
	defer s.close()
	if op != "once" && op != "run" && op != "check" {
		return provision(s, op)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGHUP, os.Interrupt)
	defer cancel()
	d := net.Dialer{Timeout: 4 * time.Second}
	return "OK", run(ctx, s, op, d.DialContext)
}

func main() {
	os.Clearenv()
	log.SetOutput(io.Discard)
	if len(os.Args) == 2 {
		if out, e := dispatch(os.Args[1]); e == nil {
			fmt.Println(out)
			return
		}
	}
	fmt.Fprintln(os.Stderr, "hl-ha-read: disabled or invalid")
	os.Exit(1)
}
