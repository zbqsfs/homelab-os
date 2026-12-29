// Command hlops is a local operator client. It never listens for HTTP requests.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"homelab-agent/internal/actions"
	"homelab-agent/internal/nettrial"
	"homelab-agent/internal/trial"
)

func main() {
	syscall.Umask(0077)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: hlops baseline|check|read|audit|plan|apply|undo-plan|acknowledge|network-plan")
	}
	op := args[0]
	f := flag.NewFlagSet(op, flag.ContinueOnError)
	var v any
	var err error
	switch op {
	case "baseline":
		duration := f.Duration("duration", 30*time.Minute, "passive local counters")
		dir := f.String("dir", "/mnt/hl-data", "existing volume")
		if f.Parse(args[1:]) != nil || f.NArg() != 0 {
			return errors.New("invalid options")
		}
		return trial.Watch(ctx, *dir, false, *duration, os.Stdout)
	case "network-plan":
		if len(args) != 1 {
			return errors.New("network-plan reads a single lab policy from stdin")
		}
		r := io.LimitedReader{R: os.Stdin, N: 16385}
		dec := json.NewDecoder(&r)
		dec.DisallowUnknownFields()
		var q nettrial.Request
		if dec.Decode(&q) != nil || dec.Decode(new(any)) != io.EOF || r.N == 0 {
			return errors.New("invalid lab policy")
		}
		v, err = nettrial.Build(q, time.Now())
	default:
		q := actions.Request{Op: op}
		f.StringVar(&q.Dir, "dir", "", "private operator directory")
		f.StringVar(&q.Target, "target", "", "approved alias")
		f.StringVar(&q.Value, "value", "", "desired state")
		f.StringVar(&q.Confirm, "confirm", "", "plan token")
		if f.Parse(args[1:]) != nil || f.NArg() != 0 {
			return errors.New("invalid options")
		}
		v, err = actions.Run(ctx, q)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(v)
}
