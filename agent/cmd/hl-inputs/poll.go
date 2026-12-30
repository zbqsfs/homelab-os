package main

import (
	"context"
	"crypto/sha256"
	"time"

	"homelab-agent/internal/projection"
)

type source struct {
	routeID  string
	c        client
	interval time.Duration
	valid    func() bool
	put      func(string, []byte) error
	drop     func(string) error
}

func (s source) withdraw() error {
	var e error
	for _, id := range ids(s.routeID) {
		if s.drop(id) != nil {
			e = invalid
		}
	}
	return e
}
func (s source) poll(parent context.Context, forever bool, watch time.Duration) (err error) {
	defer func() {
		if recover() != nil {
			err = revoked
		}
		if (forever || err == revoked) && s.withdraw() != nil {
			err = invalid
		}
	}()
	ctx, cancel := context.WithCancel(parent)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		defer func() {
			if recover() != nil {
				cancel()
			}
		}()
		tick := time.NewTicker(watch)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if !s.valid() {
					cancel()
					return
				}
			}
		}
	}()
	defer func() { cancel(); <-stopped }()
	high := map[string]int64{}
	digests := map[string][32]byte{}
	for {
		if ctx.Err() != nil || !s.valid() {
			return revoked
		}
		b, e := s.c.get(ctx, s.routeID)
		if e == revoked || ctx.Err() != nil || !s.valid() {
			return revoked
		}
		projected := extract(s.routeID, b, time.Now())
		complete := true
		for _, id := range ids(s.routeID) {
			body := projected[id]
			ok := false
			if body != nil {
				at, _ := projection.SampleTime(id, body)
				hash := sha256.Sum256(body)
				if at.UnixMilli() > high[id] || at.UnixMilli() == high[id] && hash == digests[id] {
					if s.put(id, body) == nil {
						high[id], digests[id] = at.UnixMilli(), hash
						ok = true
					}
				}
			}
			if !ok {
				complete = false
				if s.drop(id) != nil {
					return revoked
				}
			}
		}
		if !s.valid() || ctx.Err() != nil {
			return revoked
		}
		if !forever {
			if !complete {
				return invalid
			}
			return nil
		}
		select {
		case <-ctx.Done():
			if parent.Err() != nil {
				return nil
			}
			return revoked
		case <-time.After(s.interval):
		}
	}
}
