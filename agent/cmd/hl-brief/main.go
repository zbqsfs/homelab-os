// hl-brief reads one pre-opened household export from descriptor 3. No paths
// are accepted from argv, environment variables or JSON-RPC clients.
package main

import (
	"fmt"
	"os"

	"homelab-agent/internal/brief"
)

func run() bool {
	if len(os.Args) != 1 {
		return false
	}
	f := os.NewFile(3, "summary")
	if f == nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	return brief.Serve(f, os.Stdin, os.Stdout) == nil
}
func main() {
	if !run() {
		fmt.Fprintln(os.Stderr, "hl-brief requires a valid household export on descriptor 3 and bounded MCP input")
		os.Exit(1)
	}
}
