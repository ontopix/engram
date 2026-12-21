//go:build darwin && arm64 && !ios

package journalstore

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestPhysicalDirectory(t *testing.T) {
	dir := privateDir(t)
	parent := filepath.Dir(dir)
	alias := filepath.Join(parent, "alias")
	must(t, os.Symlink(dir, alias))
	must(t, os.Symlink(parent, alias+"-parent"))
	for _, path := range []string{"", ".", dir + "/.", dir + "//", strings.Repeat("/", 1025),
		dir + "-missing", alias, filepath.Join(alias+"-parent", "journal")} {
		_, err := Admin(path)
		denied(t, err)
	}
	must(t, os.Chmod(dir, 0755))
	_, err := Admin(dir)
	denied(t, err)
	must(t, os.Chmod(dir, 0700))
	must(t, os.Chmod(parent, 0777))
	_, err = Admin(dir)
	denied(t, err)
	for _, name := range []string{".git", "HEAD", "objects", "refs", marker, "state", "next"} {
		t.Run(name, func(t *testing.T) {
			dir := privateDir(t)
			must(t, os.WriteFile(filepath.Join(filepath.Dir(dir), name), []byte("unrelated"), 0600))
			_, err := Admin(dir)
			denied(t, err)
		})
	}
}

func TestRejectDamagedInventory(t *testing.T) {
	for _, fault := range []string{"restore", "prefix", "missing", "extra", "duplicate", "case", "hardlink",
		"symlink", "fifo", "mode", "directory", "oversize", "header", "nested", "replacement"} {
		t.Run(fault, func(t *testing.T) {
			dir, ctx, a := privateDir(t), t.Context(), new(owner)
			first, second := []byte("old"), []byte("new")
			s := openData(t, dir, a)
			must(t, swap(ctx, s, seal{}, first))
			previous := a.current
			must(t, swap(ctx, s, previous, second))
			current := a.current
			old := filepath.Join(dir, nameOf(previous))
			path := filepath.Join(dir, nameOf(current))
			switch fault {
			case "restore":
				must(t, os.WriteFile(path, first, 0600))
			case "prefix":
				must(t, os.WriteFile(old, second, 0600))
			case "missing":
				must(t, os.Rename(old, dir+"-old"))
			case "extra":
				must(t, os.WriteFile(filepath.Join(dir, "other"), first, 0600))
			case "duplicate":
				must(t, os.WriteFile(filepath.Join(dir, nameOf(key(2, first))), first, 0600))
			case "case":
				must(t, os.Rename(path, filepath.Join(dir, strings.ToUpper(nameOf(current)))))
			case "hardlink":
				must(t, os.Link(path, dir+"-other"))
			case "symlink":
				must(t, os.Rename(path, dir+"-other"))
				must(t, os.Symlink(dir+"-other", path))
			case "fifo":
				must(t, os.Rename(path, dir+"-other"))
				must(t, syscall.Mkfifo(path, 0600))
			case "mode":
				must(t, os.Chmod(path, 0644))
			case "directory":
				must(t, os.Chmod(dir, 0755))
			case "oversize":
				must(t, os.Truncate(path, dataMax+1))
			case "header":
				must(t, os.Truncate(filepath.Join(dir, marker), 0))
			case "nested":
				child := filepath.Join(dir, "nested")
				must(t, os.Mkdir(child, 0700))
				_, err := Admin(child)
				denied(t, err)
			case "replacement":
				must(t, os.Rename(dir, dir+"-old"))
				must(t, os.Mkdir(dir, 0700))
				for _, name := range []string{marker, nameOf(previous), nameOf(current)} {
					b, err := os.ReadFile(filepath.Join(dir+"-old", name))
					must(t, err)
					must(t, os.WriteFile(filepath.Join(dir, name), b, 0600))
				}
			}
			raw, err := s.Load(ctx)
			denied(t, err)
			denied(t, swap(ctx, s, current, first))
			blocked(t, dir, a)
			if raw != nil || current != a.current {
				t.Fatal("damaged preimage yielded data or changed slot")
			}
		})
	}
}

func TestCASRechecks(t *testing.T) {
	for _, phase := range []string{"before", "after"} {
		for _, fault := range []string{"foreign", "directory", "old", "new", "identity"} {
			t.Run(phase+"/"+fault, func(t *testing.T) {
				dir, ctx, a := privateDir(t), t.Context(), new(owner)
				s := openData(t, dir, a)
				first, second := []byte("first"), []byte("second")
				must(t, swap(ctx, s, seal{}, first))
				old, next := a.current, key(2, second)
				path := filepath.Join(dir, nameOf(next))
				other := filepath.Join(dir, "foreign")
				injected := false
				damage := func() error {
					injected = true
					switch fault {
					case "foreign":
						must(t, os.WriteFile(other, first, 0600))
					case "directory":
						must(t, os.Rename(dir, dir+"-saved"))
						must(t, os.Mkdir(dir, 0700))
						must(t, os.WriteFile(other, first, 0600))
					case "old":
						must(t, os.Truncate(filepath.Join(dir, nameOf(old)), 0))
					case "new":
						must(t, os.Truncate(path, 0))
					case "identity":
						must(t, os.Rename(path, dir+"-saved"))
						must(t, os.WriteFile(path, second, 0600))
					}
					return nil
				}
				if phase == "before" {
					a.onLoad = func() {
						if _, err := os.Lstat(path); err == nil && !injected {
							must(t, damage())
						}
					}
				} else {
					a.after = damage
				}
				denied(t, swap(ctx, s, old, second))
				if !injected || (phase == "before" && a.current != old) || (phase == "after" && a.current != next) {
					t.Fatal("wrong commit boundary")
				}
				if fault == "foreign" || fault == "directory" {
					got, err := os.ReadFile(other)
					must(t, err)
					if !bytes.Equal(got, first) {
						t.Fatal("overwrote unrelated data")
					}
				}
				if fault != "identity" || phase == "before" {
					blocked(t, dir, a)
				}
			})
		}
	}
}

func TestAmbiguousDataCAS(t *testing.T) {
	for _, fault := range []string{"before", "after", "lost", "rollback"} {
		t.Run(fault, func(t *testing.T) {
			dir, ctx, a := privateDir(t), t.Context(), new(owner)
			s := openData(t, dir, a)
			b := []byte("uncertain")
			switch fault {
			case "before":
				a.before = func() error { return privateFailure }
			case "after":
				a.after = func() error { return privateFailure }
			case "lost":
				a.after = func() error { a.lost = true; return nil }
			case "rollback":
				a.after = func() error { a.current = seal{}; return nil }
			}
			denied(t, swap(ctx, s, seal{}, b))
			denied(t, swap(ctx, s, seal{}, b))
			if fault == "after" {
				got, err := openData(t, dir, a).Load(ctx)
				must(t, err)
				if !bytes.Equal(got, b) {
					t.Fatal("lost acknowledged image")
				}
			} else {
				blocked(t, dir, a)
			}
		})
	}
}

func TestCapacity(t *testing.T) {
	ctx := t.Context()
	big := make([]byte, adminMax+1)
	dir := privateDir(t)
	img, err := Admin(dir)
	must(t, err)
	denied(t, img.Put(ctx, key(1, big), big))
	denied(t, swap(ctx, openData(t, dir, new(owner)), seal{}, big[:dataMax+1]))
	for _, count := range []bool{false, true} {
		dir := privateDir(t)
		img, err := Admin(dir)
		must(t, err)
		n, b := maxTotal/adminMax, big[:adminMax]
		if count {
			n, b = maxImages, big[:1]
		}
		must(t, img.Put(ctx, key(1, b), b))
		for i := 2; i <= n; i++ {
			must(t, os.WriteFile(filepath.Join(dir, nameOf(key(uint64(i), b))), b, 0600))
		}
		extra := key(uint64(n+1), b[:1])
		denied(t, img.Put(ctx, extra, b[:1]))
		path := filepath.Join(dir, nameOf(extra))
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("capacity failure wrote an image")
		}
		_, err = img.Get(ctx, key(1, b))
		must(t, err)
		must(t, os.WriteFile(path, b[:1], 0600))
		_, err = Admin(dir)
		denied(t, err)
	}
}
