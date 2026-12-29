// Command hlctl inspects a host or manages a disconnected observer image.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"homelab-agent/internal/lifecycle"
	"homelab-agent/internal/observe"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: hlctl <digest|preflight|plan|install|upgrade|verify|rollback|disable|uninstall|purge|configure|recover|audit|live-*|trial-*> [options]")
		os.Exit(2)
	}
	op := os.Args[1]
	var opts lifecycle.Options
	var device string
	flags := flag.NewFlagSet("hlctl "+op, flag.ExitOnError)
	flags.StringVar(&opts.PlanAction, "action", "", "operation to preview in plan or preflight")
	flags.StringVar(&opts.Root, "root", "", "private offline target; / for host inspection or explicit live-*")
	flags.StringVar(&device, "device", "", "expected block device, live-* requires /dev/disk/by-uuid/...")
	flags.StringVar(&opts.Bundle, "bundle", "", "reviewed binary and dist directory")
	flags.StringVar(&opts.SHA256, "sha256", "", "pinned release digest")
	flags.StringVar(&opts.Config, "config", "", "private site, observer and auth files (first install or configure)")
	flags.StringVar(&opts.HistorySHA256, "history-sha256", "", "acknowledge changed offline history after audit")
	flags.BoolVar(&opts.KeepData, "keep-data", false, "explicitly preserve private data on uninstall")
	flags.StringVar(&opts.ConfirmPlan, "confirm-plan", "", "digest returned by the previous live-plan or trial-plan")
	flags.StringVar(&opts.ConfirmRevision, "confirm-revision", "", "audited retained revision for configure")
	flags.StringVar(&opts.ConfirmPurge, "confirm-purge", "", "audited retained revision")
	if err := flags.Parse(os.Args[2:]); err != nil || flags.NArg() != 0 {
		os.Exit(2)
	}
	opts.ValidateConfig = func(dir string) error { _, err := observe.Load(dir); return err }
	var report lifecycle.Report
	var err error
	if strings.HasPrefix(op, "live-") || strings.HasPrefix(op, "trial-") {
		report, err = lifecycle.Trial(op, device, opts)
	} else if opts.ConfirmPlan != "" {
		err = fmt.Errorf("-confirm-plan is only valid for live-* and trial-* actions")
	} else if op == "digest" {
		var digest string
		digest, err = lifecycle.Digest(opts.Bundle)
		if err == nil {
			fmt.Println(digest)
			return
		}
	} else if opts.Root == "/" && (op == "preflight" || op == "plan") {
		report, err = lifecycle.PreflightLive(device)
	} else {
		report, err = lifecycle.Run(op, opts)
	}
	if err != nil && len(report.Blockers) == 0 {
		report.Blockers = append(report.Blockers, err.Error())
	}
	if e := json.NewEncoder(os.Stdout).Encode(report); e != nil || err != nil {
		os.Exit(1)
	}
}
