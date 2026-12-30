package main

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"

	"homelab-agent/cmd/hl-inputs/publisher"
)

func execute(op string) (string, error) {
	disk, e := openDisk(op)
	if e != nil {
		return "", invalid
	}
	defer disk.Close()
	switch op {
	case "init":
		pk, k, e := ed25519.GenerateKey(nil)
		if e != nil {
			return "", invalid
		}
		defer clear(k)
		if disk.Create("mihomo.seed", k.Seed()) != nil {
			return "", invalid
		}
		return hex.EncodeToString(pk), nil
	case "public", "withdraw":
		pk, e := disk.public()
		if e != nil {
			return "", invalid
		}
		if op == "public" {
			return hex.EncodeToString(pk), nil
		}
		return "OK", disk.withdraw(pk)
	case "check":
		id, e := disk.read()
		clear(id.seed[:])
		return "OK", e
	case "once", "run":
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
		defer stop()
		return "OK", poll(ctx, disk, local, op == "run", interval)
	}
	return "", invalid
}
func main() {
	log.SetOutput(io.Discard)
	os.Clearenv()
	if len(os.Args) == 2 && publisher.Harden() == nil {
		if output, e := execute(os.Args[1]); e == nil {
			fmt.Println(output)
			return
		}
	}
	fmt.Fprintln(os.Stderr, "hl-mihomo-read: disabled or refused")
	os.Exit(1)
}
