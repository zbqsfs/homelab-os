// Command hl-share operates on one admin-selected scratch share only.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"

	"homelab-agent/internal/testshare"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: hl-share <list|upload|download|rename|trash|restore> -mount DIR -device SOURCE -dir LEAF [options]")
		os.Exit(2)
	}
	result, err := run(os.Args[1], os.Args[2:])
	if err == nil && result != nil {
		err = json.NewEncoder(os.Stdout).Encode(result)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(op string, args []string) (any, error) {
	var l testshare.Location
	var name, to, version, confirm, id string
	f := flag.NewFlagSet("hl-share "+op, flag.ContinueOnError)
	f.SetOutput(io.Discard) // malformed input may include private paths or credentials
	arg := func(ptr *string, key, usage string) {
		f.Func(key, usage, func(value string) error {
			if value == "" || *ptr != "" {
				return testshare.ErrArguments
			}
			*ptr = value
			return nil
		})
	}
	arg(&l.Mount, "mount", "absolute private test mount under /mnt or /media")
	arg(&l.Device, "device", "/dev/disk/by-uuid/... or //server/share")
	arg(&l.Dir, "dir", "dedicated, marked hl-test-* directory")
	arg(&name, "name", "single filename")
	arg(&to, "to", "new name for rename")
	arg(&version, "version", "exact current version from list")
	arg(&id, "id", "trash ID from list")
	arg(&confirm, "confirm", "digest from the trash preview")
	if err := f.Parse(args); err != nil {
		return nil, testshare.ErrArguments
	}
	if f.NArg() != 0 || !slices.Contains([]string{"list", "download", "upload", "rename", "trash", "restore"}, op) ||
		(to != "") != (op == "rename") || (id != "") != (op == "restore") || confirm != "" && op != "trash" ||
		(name != "") != (op != "list" && op != "restore") || (version != "") != (op != "list" && op != "upload") {
		return nil, testshare.ErrArguments
	}
	s, err := testshare.Open(l)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	switch op {
	case "list":
		return s.List()
	case "upload":
		return s.Upload(name, os.Stdin)
	case "download":
		return nil, s.Download(name, version, os.Stdout)
	case "rename":
		return s.Rename(name, to, version)
	case "trash":
		if confirm == "" {
			return s.Preview(name, version)
		}
		return s.Trash(name, version, confirm)
	case "restore":
		return s.Restore(id, version)
	}
	return nil, testshare.ErrArguments
}
