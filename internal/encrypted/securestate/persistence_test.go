//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package securestate

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestPersistenceFailures(t *testing.T) {
	const name = "synthetic-private-name"
	old, next := []byte("synthetic-original"), []byte("synthetic-replacement")
	injected := fmt.Errorf("simulated failure with %s and %s", name, next)
	for _, fault := range []string{
		"short", "write", "file sync", "close", "stage verification", "rename",
		"lost rename reply", "directory sync", "published verification",
	} {
		t.Run(fault, func(t *testing.T) {
			dir := home(t)
			s := acquire(t, dir)
			must(t, s.Replace(name, nil, old))
			ops := &s.d.ops
			want, uncertain := old, false
			switch fault {
			case "short":
				ops.write = func(fd int, p []byte) (int, error) {
					return syscall.Write(fd, p[:len(p)-1])
				}
			case "write":
				ops.write = func(int, []byte) (int, error) { return 0, injected }
			case "file sync":
				ops.sync = func(int) error { return injected }
			case "close":
				ops.close = func(fd int) error {
					must(t, syscall.Close(fd))
					return injected
				}
			case "stage verification":
				ops.write = func(fd int, p []byte) (int, error) {
					return syscall.Write(fd, make([]byte, len(p)))
				}
			case "rename":
				ops.rename = func(int, string, string, bool) error { return injected }
			case "lost rename reply":
				want, uncertain = next, true
				ops.rename = func(fd int, a, b string, create bool) error {
					must(t, renameAt(fd, a, b, create))
					return injected
				}
			case "directory sync", "published verification":
				want, uncertain = next, true
				ops.sync = func(fd int) error {
					if fd != s.d.fd {
						return flush(fd)
					}
					if fault == "directory sync" {
						return injected
					}
					want = []byte("external mutation")
					must(t, os.WriteFile(filepath.Join(dir, name), want, 0600))
					return flush(fd)
				}
			}
			err := s.Replace(name, old, next)
			if err == nil || errors.Is(err, ErrUncertain) != uncertain || errors.Is(err, injected) {
				t.Fatalf("wrong failure classification %v", err)
			}
			diagnostic := fmt.Sprintf("%v %+v %#v %q %#v", err, err, err, s, *s)
			for _, secret := range []string{dir, name, string(old), string(next), "simulated"} {
				if strings.Contains(diagnostic, secret) {
					t.Fatal("diagnostics exposed private data")
				}
			}
			must(t, s.Close())
			entries, err := os.ReadDir(dir)
			must(t, err)
			if len(entries) != 1 || entries[0].Name() != name {
				t.Fatal("unexpected staging residue")
			}
			expect(t, acquire(t, dir), name, want)
		})
	}
}

func TestRecheckBeforePublication(t *testing.T) {
	for _, change := range []string{"modified", "replaced", "missing", "linked", "git", "moved"} {
		t.Run(change, func(t *testing.T) {
			parent := home(t)
			dir := filepath.Join(parent, "home")
			must(t, os.Mkdir(dir, 0700))
			s := acquire(t, dir)
			const name = "state"
			path := filepath.Join(dir, name)
			old, next := []byte("original"), []byte("replacement")
			must(t, s.Replace(name, nil, old))
			want := old
			s.d.ops.sync = func(fd int) error {
				if fd == s.d.fd {
					t.Fatal("unexpected publication")
				}
				must(t, flush(fd))
				switch change {
				case "modified":
					want = []byte("modified")
					must(t, os.WriteFile(path, want, 0600))
				case "replaced":
					must(t, os.Rename(path, path+".saved"))
					must(t, os.WriteFile(path, old, 0600))
				case "missing":
					must(t, os.Remove(path))
					want = nil
				case "linked":
					must(t, os.Link(path, path+".link"))
				case "git":
					must(t, os.Mkdir(filepath.Join(parent, ".git"), 0700))
				case "moved":
					must(t, os.Rename(dir, dir+".moved"))
					must(t, os.Mkdir(dir, 0700))
					if _, err := s.d.load(name); err != nil {
						t.Fatal("lost pinned descriptor")
					}
					path = filepath.Join(dir+".moved", name)
				}
				return nil
			}
			if err := s.Replace(name, old, next); err == nil || errors.Is(err, ErrUncertain) {
				t.Fatal("missed change before publication")
			}
			got, err := os.ReadFile(path)
			if want == nil {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatal("recreated missing state")
				}
			} else if err != nil || !bytes.Equal(got, want) {
				t.Fatal("changed the original target")
			}
			if change == "moved" {
				if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("changed replacement directory")
				}
			}
		})
	}
}

func TestExclusiveCreationAtRename(t *testing.T) {
	s := acquire(t, home(t))
	winner := []byte("other writer")
	s.d.ops.rename = func(fd int, a, b string, create bool) error {
		must(t, os.WriteFile(filepath.Join(s.Root(), b), winner, 0600))
		return renameAt(fd, a, b, create)
	}
	if err := s.Replace("state", nil, []byte("late")); !errors.Is(err, ErrConflict) {
		t.Fatal("creation did not report conflict")
	}
	expect(t, s, "state", winner)
}
