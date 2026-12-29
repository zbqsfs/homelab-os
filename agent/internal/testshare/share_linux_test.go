package testshare

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/unix"
)

const testDir = "hl-test-scratch"

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func tempMount(t *testing.T) (int, Location, string) {
	t.Helper()
	m := t.TempDir()
	dir := filepath.Join(m, testDir)
	must(t, os.Mkdir(dir, 0700))
	must(t, os.WriteFile(filepath.Join(dir, marker), []byte("homelab-test-share-v1 "+testDir+"\n"), 0600))
	base, err := unix.Open(m, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	must(t, err)
	t.Cleanup(func() { unix.Close(base) })
	l := Location{Mount: "/mnt/share-test", Device: "//nas.example/scratch", Dir: testDir}
	return base, l, dir
}
func scratch(t *testing.T) (*Share, string) {
	t.Helper()
	parent, loc, path := tempMount(t)
	s, err := openDedicated(parent, loc, func() error { return nil })
	must(t, err)
	s.mounted = func() error { return nil }
	t.Cleanup(func() { must(t, s.Close()) })
	return s, path
}
func upload(t *testing.T, s *Share, name, content string) Entry {
	t.Helper()
	e, err := s.Upload(name, strings.NewReader(content))
	must(t, err)
	return e
}
func TestShareCycle(t *testing.T) {
	s, _ := scratch(t)
	first := upload(t, s, "测试-A.bin", "sample")
	var buf bytes.Buffer
	must(t, s.Download(first.Name, first.Version, &buf))
	if buf.String() != "sample" {
		t.Fatal("download")
	}
	if _, err := s.Upload("测试-a.bin", strings.NewReader("other")); !errors.Is(err, ErrExists) {
		t.Fatal(err)
	}
	second, err := s.Rename(first.Name, "other.dat", first.Version)
	must(t, err)
	if second.Version == first.Version {
		t.Fatal("stale name version")
	}
	plan, err := s.Preview(second.Name, second.Version)
	must(t, err)
	if plan.Location != s.location || plan.Target != second || plan.Confirmation == "" {
		t.Fatal("incomplete confirmation")
	}
	if _, err := s.Trash(second.Name, second.Version, "wrong"); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	gone, err := s.Trash(second.Name, second.Version, plan.Confirmation)
	must(t, err)
	entries, err := s.List()
	must(t, err)
	if len(entries) != 1 || entries[0] != gone || gone.TrashID == "" {
		t.Fatal("trash inventory")
	}
	if s.Download(gone.Name, gone.Version, io.Discard) == nil {
		t.Fatal("direct trash access")
	}
	conflict := upload(t, s, "OTHER.dat", "external")
	if _, err := s.Restore(gone.TrashID, gone.Version); !errors.Is(err, ErrExists) {
		t.Fatal(err)
	}
	_, err = s.Rename(conflict.Name, "kept.dat", conflict.Version)
	must(t, err)
	restored, err := s.Restore(gone.TrashID, gone.Version)
	must(t, err)
	if restored.TrashID != "" || restored.Name != second.Name {
		t.Fatal("restore target")
	}
	buf.Reset()
	must(t, s.Download(restored.Name, restored.Version, &buf))
	if buf.String() != "sample" {
		t.Fatal("lost bytes")
	}
}
func TestShareNames(t *testing.T) {
	s, _ := scratch(t)
	for _, name := range []string{"", ".", "..", "../bad", "nested/bad", "bad\\file", "/absolute", ".hidden", ".hl-share-v1", "test.txt:stream", "bad\x00name", "bad\nname", "LPT1.bin", "NUL", "trailing.", strings.Repeat("n", 121)} {
		if _, err := s.Upload(name, strings.NewReader("unsafe")); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	files, err := s.List()
	must(t, err)
	if len(files) != 0 {
		t.Fatal("unexpected files")
	}
}
func TestShareMounts(t *testing.T) {
	for _, l := range []Location{{}, {Mount: "/", Device: "//nas.example/testing", Dir: testDir}, {Mount: "/mnt/hl-data", Device: "//nas.example/testing", Dir: testDir}, {Mount: "/mnt/testing", Device: "//a:b@nas.example/testing", Dir: testDir}, {Mount: "/mnt/testing", Device: "//nas.example/testing", Dir: ".."}} {
		if l.valid() {
			t.Fatal("unsafe location accepted")
		}
	}
	_, l, _ := tempMount(t)
	valid := "6 1 0:42 / /mnt/share-test rw - cifs //nas.example/scratch rw"
	must(t, l.checkTable(valid, "0:42"))
	for _, bad := range []string{"", strings.ReplaceAll(valid, "rw", "ro"), valid + ",nobrl", valid + ",noperm", valid + ",cache=loose", valid + ",noserverino", valid + "\n7 6 7:5 / /mnt/share-test/hl-test-scratch/sub rw - ext4 /dev/other rw", valid + "\n" + valid, strings.ReplaceAll(valid, "nas.example", "other.example")} {
		if l.checkTable(bad, "0:42") == nil {
			t.Fatal("mount check accepted unsuitable target")
		}
	}
	l.Device = "/dev/disk/by-uuid/00000000-1111-2222-3333-444444444444"
	must(t, l.checkTable("7 6 77:2 / /mnt/share-test rw - ext4 /dev/test rw", "77:2"))
	if l.checkTable("7 6 77:2 / /mnt/share-test rw - ext4 /dev/test rw", "77:3") == nil {
		t.Fatal("wrong local block")
	}
}
func TestShareAdmission(t *testing.T) {
	for _, kind := range []string{"marker", "permissions", "link", "busy", "directory", "marker-change", "unmounted"} {
		t.Run(kind, func(t *testing.T) {
			fd, l, path := tempMount(t)
			name := filepath.Join(path, marker)
			switch kind {
			case "marker":
				must(t, os.WriteFile(name, []byte("unmarked"), 0600))
			case "permissions":
				must(t, os.Chmod(path, 0755))
			case "link":
				must(t, os.Link(name, filepath.Join(path, "hardlink")))
			case "directory":
				must(t, os.Rename(path, path+"-actual"))
				must(t, os.Symlink(path+"-actual", path))
			case "busy", "marker-change", "unmounted":
				s, err := openDedicated(fd, l, func() error { return nil })
				must(t, err)
				defer s.Close()
				if kind == "marker-change" {
					s.mounted = func() error { return nil }
					must(t, os.WriteFile(name, []byte("revoked"), 0600))
				}
				if kind == "unmounted" {
					s.mounted = func() error { return ErrMount }
				}
				if kind != "busy" {
					if _, err = s.List(); err == nil {
						t.Fatal("changed target still active")
					}
					return
				}
			}
			if s, err := openDedicated(fd, l, func() error { return nil }); err == nil {
				s.Close()
				t.Fatal("accepted unsafe share")
			}
		})
	}
}
func TestShareRejectsUnsafeEntries(t *testing.T) {
	for _, kind := range []string{"symlink", "hardlink", "subdirectory", "fifo", "public", "case clash", "hidden", "oversize"} {
		t.Run(kind, func(t *testing.T) {
			s, path := scratch(t)
			name := filepath.Join(path, "file")
			switch kind {
			case "subdirectory":
				must(t, os.Mkdir(name, 0700))
			case "fifo":
				must(t, unix.Mkfifo(name, 0600))
			case "symlink":
				must(t, os.Symlink("elsewhere", name))
			case "hardlink":
				must(t, os.WriteFile(name, []byte("data"), 0600))
				must(t, os.Link(name, name+"2"))
			case "public":
				must(t, os.WriteFile(name, nil, 0600))
				must(t, os.Chmod(name, 0644))
			case "case clash":
				must(t, os.WriteFile(name, nil, 0600))
				must(t, os.WriteFile(filepath.Join(path, "FILE"), nil, 0600))
			case "hidden":
				must(t, os.WriteFile(filepath.Join(path, ".unexpected"), nil, 0600))
			case "oversize":
				must(t, os.WriteFile(name, nil, 0600))
				must(t, os.Truncate(name, maxFile+1))
			}
			if _, err := s.List(); err == nil {
				t.Fatal("unsafe entry accepted")
			}
			if _, err := s.Upload("other", strings.NewReader("new")); err == nil {
				t.Fatal("write on unsuitable share")
			}
		})
	}
}

type concurrentInput struct {
	once   sync.Once
	change func()
}

func (x *concurrentInput) Read(_ []byte) (int, error) {
	x.once.Do(x.change)
	return 0, io.EOF
}
func TestShareConcurrentEdits(t *testing.T) {
	s, path := scratch(t)
	a := upload(t, s, "sample.txt", "one")
	plan, err := s.Preview(a.Name, a.Version)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(path, a.Name), []byte("two"), 0600))
	if _, err := s.Trash(a.Name, a.Version, plan.Confirmation); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	if _, err := s.Rename(a.Name, "other", a.Version); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if s.Download(a.Name, a.Version, &buf) == nil || buf.Len() != 0 {
		t.Fatal("stale download")
	}
	collision := filepath.Join(path, "other")
	_, err = s.Upload("other", &concurrentInput{change: func() { must(t, os.WriteFile(collision, []byte("winner"), 0600)) }})
	if !errors.Is(err, ErrExists) {
		t.Fatal(err)
	}
	b, err := os.ReadFile(collision)
	must(t, err)
	if string(b) != "winner" {
		t.Fatal("overwritten external file")
	}
	all, err := s.List()
	must(t, err)
	if len(all) != 2 {
		t.Fatal("unexpected upload residue")
	}
}

func TestShareStaleTrashAndCrossLocation(t *testing.T) {
	s, path := scratch(t)
	e := upload(t, s, "file.txt", "abc")
	plan, err := s.Preview(e.Name, e.Version)
	must(t, err)
	original := s.location
	s.location.Device = "//nas.example/other"
	if _, err := s.Trash(e.Name, e.Version, plan.Confirmation); !errors.Is(err, ErrChanged) {
		t.Fatal("confirmation valid for different share")
	}
	s.location = original
	gone, err := s.Trash(e.Name, e.Version, plan.Confirmation)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(path, pathOf(gone)), []byte("XYZ"), 0600))
	if _, err := s.Restore(gone.TrashID, gone.Version); !errors.Is(err, ErrChanged) {
		t.Fatal("stale restore succeeded")
	}
}

func TestShareFullAndAtomicRaces(t *testing.T) {
	if !errors.Is(capacity(make([]Entry, maxEntries), "x", 0, true), ErrLimit) ||
		!errors.Is(capacity([]Entry{{TrashID: "id", Size: maxTotal}}, "x", 1, true), ErrLimit) {
		t.Fatal("missing limit")
	}
	s, path := scratch(t)
	a := upload(t, s, "before", "keep")
	_, st, err := s.read(a.Name, io.Discard)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(path, "after"), []byte("external"), 0600))
	if _, err := s.publish(a.Name, "after", st, nil); !errors.Is(err, ErrExists) {
		t.Fatal("published over existing destination")
	}
	must(t, os.WriteFile(filepath.Join(path, "before"), []byte("externally changed"), 0600))
	if _, err := s.publish(a.Name, "other", st, nil); !errors.Is(err, ErrChanged) {
		t.Fatal("changed source was published")
	}
}
