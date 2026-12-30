// A separate composition root makes upstream control endpoints and workers
// unreachable in the household process, even with an old site directory.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"homelab-agent/internal/auth"
	"homelab-agent/internal/observe"
)

func main() {
	debug.SetMemoryLimit(160 << 20)
	time.Local = time.FixedZone("Asia/Shanghai", 8*3600)
	syscall.Umask(0077)
	duration := flag.Duration("trial", 24*time.Hour, "bounded manual trial (max 72h)")
	service := flag.Bool("service", false, "run the installed observe profile under supervision until stopped")
	dir := flag.String("data", "", "private directory")
	dist := flag.String("static", "", "dist directory")
	listen := flag.String("listen", "127.0.0.1:4180", "nginx upstream")
	url := flag.String("mihomo-url", "http://127.0.0.1:9090", "local controller")
	check := flag.Bool("check", false, "validate private site and observe configuration only")
	initAuth := flag.Bool("init-auth", false, "initialize or rotate password on stdin")
	out := flag.String("out", "", "auth.json destination")
	flag.Parse()
	explicitTrial := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "trial" {
			explicitTrial = true
		}
	})
	if flag.NArg() != 0 || *initAuth && *check || *service && (explicitTrial || *initAuth || *check || *out != "") {
		log.Fatal("invalid arguments")
	}
	if *initAuth {
		if *out == "" {
			log.Fatal("explicit -out required")
		}
		if err := auth.RunInitCLI(*out, ""); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *dir == "" {
		log.Fatal("explicit -data required")
	}
	p, err := observe.Load(*dir)
	if err != nil {
		log.Fatal(err)
	}
	if *check {
		fmt.Printf("%s v1 configuration OK (no host checks)\n", p.Mode)
		return
	}
	// Let the monitor handle a closed stdout as a failed report and shut down cleanly.
	signal.Ignore(syscall.SIGPIPE)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if *service {
		err = p.ServeService(ctx, *listen, *dist, *url)
	} else {
		err = p.ServeTrial(ctx, *listen, *dist, *url, *duration)
	}
	if err != nil {
		log.Fatal(err)
	}
}
