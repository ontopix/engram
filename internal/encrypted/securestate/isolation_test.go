//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package securestate

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func rejectHome(t *testing.T, dir string) {
	t.Helper()
	if s, err := Open(t.Context(), dir); err == nil || s != nil {
		t.Fatal("opened unsafe directory")
	}
	path := dir + "/exchange"
	if got, err := ReadPrivate(path); got != nil || err == nil {
		t.Fatal("read through unsafe directory")
	}
	if err := WritePrivate(path, []byte("new")); err == nil {
		t.Fatal("wrote through unsafe directory")
	}
}

func TestDirectoryIsolation(t *testing.T) {
	root := home(t)
	dir := filepath.Join(root, "store")
	must(t, os.Mkdir(dir, 0700))
	alias := filepath.Join(root, "alias")
	must(t, os.Symlink(root, alias))
	for _, path := range []string{
		"relative", "/", dir + "/", root + "//store", root + "/./store",
		dir + "/../store", dir + "/missing", root + "/bad\x00dir", alias, alias + "/store",
	} {
		rejectHome(t, path)
	}
	for _, mode := range []os.FileMode{0710, 0755, 0700 | os.ModeSticky, 0500} {
		must(t, os.Chmod(dir, mode))
		rejectHome(t, dir)
	}
	must(t, os.Chmod(dir, 0700))
	must(t, os.Chmod(root, 0777))
	rejectHome(t, dir)
	must(t, os.Chmod(root, 0700))
	s := acquire(t, dir)
	must(t, os.Chmod(dir, 0750))
	if _, err := s.Read("state"); err == nil {
		t.Fatal("lost directory isolation")
	}
	if err := s.Replace("state", nil, []byte("new")); err == nil {
		t.Fatal("published in a public directory")
	}
}

func TestOutsideGit(t *testing.T) {
	for _, kind := range []string{"worktree", "gitfile", "link", "component", "bare", "linked"} {
		t.Run(kind, func(t *testing.T) {
			root := home(t)
			marker := filepath.Join(root, ".git")
			switch kind {
			case "worktree":
				must(t, os.Mkdir(marker, 0700))
			case "gitfile":
				must(t, os.WriteFile(marker, []byte("gitdir: elsewhere"), 0600))
			case "link":
				must(t, os.Symlink("missing", marker))
			case "component":
				root = filepath.Join(root, ".GiT")
				must(t, os.Mkdir(root, 0700))
			case "bare":
				must(t, os.WriteFile(filepath.Join(root, "HEAD"), []byte("ref: refs/heads/test"), 0600))
				for _, name := range []string{"objects", "refs"} {
					must(t, os.Mkdir(filepath.Join(root, name), 0700))
				}
			case "linked":
				for _, name := range []string{"HEAD", "commondir"} {
					must(t, os.WriteFile(filepath.Join(root, name), []byte("linked"), 0600))
				}
			}
			rejectHome(t, root)
			dir := filepath.Join(root, "child")
			must(t, os.Mkdir(dir, 0700))
			rejectHome(t, dir)
		})
	}
}

func TestSharedHomeAndUnsafeEntries(t *testing.T) {
	dir := home(t)
	path := func(name string) string { return filepath.Join(dir, name) }
	must(t, os.Mkdir(path("objects"), 0700))
	must(t, os.WriteFile(path("config"), []byte("unrelated"), 0644))
	must(t, os.Chmod(path("config"), 0644))
	must(t, os.WriteFile(path("hard"), []byte("private"), 0600))
	must(t, os.Link(path("hard"), path("duplicate")))
	must(t, os.Symlink("missing", path("dangling")))
	must(t, os.Symlink("state", path("symlink")))
	must(t, syscall.Mkfifo(path("pipe"), 0600))
	must(t, os.WriteFile(path("huge"), nil, 0600))
	must(t, os.Truncate(path("huge"), maxSize+1))
	s := acquire(t, dir)
	if err := s.Replace("HEAD", nil, []byte("marker")); err == nil || errors.Is(err, ErrUncertain) {
		t.Fatal("allowed a write to create a Git directory layout")
	}
	expect(t, s, "HEAD", nil)
	must(t, s.Replace("state", nil, []byte("original")))
	for _, name := range []string{"objects", "config", "hard", "dangling", "symlink", "pipe", "huge"} {
		if got, err := s.Read(name); got != nil || err == nil {
			t.Fatal("read unsafe state")
		}
		if err := s.Replace(name, nil, []byte("replacement")); err == nil {
			t.Fatal("overwrote unsafe state")
		}
		if got, err := ReadPrivate(path(name)); got != nil || err == nil {
			t.Fatal("read unsafe exchange")
		}
		if err := WritePrivate(path(name), []byte("replacement")); err == nil {
			t.Fatal("overwrote unsafe exchange")
		}
	}
	expect(t, s, "state", []byte("original"))
	must(t, os.Link(path("state"), path("second-link")))
	if err := s.Replace("state", []byte("original"), []byte("changed")); err == nil {
		t.Fatal("replaced a hard-linked file")
	}
}

func TestNamesSizesAndAbsence(t *testing.T) {
	s := acquire(t, home(t))
	for _, name := range []string{"", ".", "..", ".Git", "a/b", "/absolute", "a\\b", "a\x00", "a\n", "a b", "á", ".securestate+tmp", strings.Repeat("x", 81)} {
		if got, err := s.Read(name); got != nil || err == nil {
			t.Fatal("invalid read name")
		}
		if err := s.Replace(name, nil, []byte("x")); err == nil {
			t.Fatal("invalid write name")
		}
	}
	name := strings.Repeat("Az.0-_ab", 10)
	path := filepath.Join(s.Root(), name)
	if got, err := ReadPrivate(path); got != nil || err == nil {
		t.Fatal("missing exchange")
	}
	if s.Replace(name, nil, nil) == nil || WritePrivate(path, nil) == nil {
		t.Fatal("nil payload")
	}
	if err := s.Replace(name, []byte{}, []byte("first")); !errors.Is(err, ErrConflict) {
		t.Fatal("matched empty with absent")
	}
	must(t, s.Replace(name, nil, []byte{}))
	expect(t, s, name, []byte{})
	if err := s.Replace(name, nil, []byte("first")); !errors.Is(err, ErrConflict) {
		t.Fatal("matched absent with empty")
	}
	over := bytes.Repeat([]byte{0xab}, maxSize+1)
	if s.Replace(name, []byte{}, over) == nil || WritePrivate(filepath.Join(s.Root(), "oversized"), over) == nil {
		t.Fatal("exceeded file limit")
	}
	expect(t, s, name, []byte{})
	full := over[:maxSize]
	must(t, s.Replace(name, []byte{}, full))
	expect(t, s, name, full)
	got, err := ReadPrivate(path)
	if err != nil || !bytes.Equal(got, full) {
		t.Fatal("private round trip")
	}
	if err := WritePrivate(path, []byte("changed")); !errors.Is(err, ErrConflict) {
		t.Fatal("exchange overwrite")
	}
	st, err := os.Lstat(path)
	must(t, err)
	if st.Mode() != 0600 || st.Size() != maxSize {
		t.Fatal("incorrect mode or size")
	}
}

func TestDifferentSpellingCannotAccessAnotherName(t *testing.T) {
	s := acquire(t, home(t))
	value := []byte("first")
	must(t, s.Replace("First", nil, value))
	if data, _ := s.Read("first"); data != nil {
		t.Fatal("read through an alias")
	}
	if s.Replace("first", value, []byte("second")) == nil {
		t.Fatal("overwrote a different name")
	}
	expect(t, s, "First", value)
}
