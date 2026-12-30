package lifecycle

import (
	"io/fs"
	"os"
	"strings"
)

// Both image and manual transactions share the same manifest paths. Live
// trials open ONLY the dedicated mount, never a writable handle to /.
// Keeping that FD open also prevents fall-through to the underlying system
// partition on mount loss. Reject every object outside the two owned trees.
type tree interface {
	FS() fs.FS
	Name() string
	Open(string) (*os.File, error)
	OpenFile(string, int, fs.FileMode) (*os.File, error)
	Lstat(string) (os.FileInfo, error)
	Readlink(string) (string, error)
	Mkdir(string, fs.FileMode) error
	Link(string, string) error
	Symlink(string, string) error
	Remove(string) error
	Rename(string, string) error
}

type volumeTree struct {
	root *os.Root
	base string
}

func volumePath(p string) string {
	if p == volume {
		return "."
	}
	if fs.ValidPath(p) && (p == volume+"/apps" || p == purgeIntent || p == app || strings.HasPrefix(p, app+"/") || p == ledger || strings.HasPrefix(p, ledger+"/")) {
		return strings.TrimPrefix(p, volume+"/")
	}
	// os.Root rejects absolute paths; no fallback to the original path.
	return "/invalid"
}
func (t volumeTree) Name() string                    { return t.base }
func (t volumeTree) Open(p string) (*os.File, error) { return t.root.Open(volumePath(p)) }
func (t volumeTree) OpenFile(p string, flag int, mode fs.FileMode) (*os.File, error) {
	return t.root.OpenFile(volumePath(p), flag, mode)
}
func (t volumeTree) Lstat(p string) (os.FileInfo, error)    { return t.root.Lstat(volumePath(p)) }
func (t volumeTree) Readlink(string) (string, error)        { return "", fs.ErrPermission }
func (t volumeTree) Mkdir(p string, mode fs.FileMode) error { return t.root.Mkdir(volumePath(p), mode) }
func (t volumeTree) Link(a, b string) error                 { return t.root.Link(volumePath(a), volumePath(b)) }
func (t volumeTree) Symlink(string, string) error           { return fs.ErrPermission }
func (t volumeTree) Remove(p string) error                  { return t.root.Remove(volumePath(p)) }
func (t volumeTree) Rename(a, b string) error               { return t.root.Rename(volumePath(a), volumePath(b)) }

type volumeFS struct{ t volumeTree }

func (f volumeFS) Open(p string) (fs.File, error) { return f.t.Open(p) }
func (t volumeTree) FS() fs.FS                    { return volumeFS{t} }
