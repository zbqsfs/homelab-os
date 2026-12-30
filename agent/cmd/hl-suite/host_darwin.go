package main

import (
	"golang.org/x/sys/unix"
	"os"
)

func secure()                    { panic(fault("linux-only")) }
func mountGuard(s string) uint64 { panic(fault("linux-only")) }
func lockApps() *os.File         { panic(fault("linux-only")) }
func renameFresh(from, to string) {
	need(unix.RenamexNp(from, to, unix.RENAME_EXCL) == nil, "no-overwrite")
}
