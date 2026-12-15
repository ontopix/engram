//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package keyvault

import (
	"bytes"
	"context"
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

func temp(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	must(t, os.Chmod(dir, 0700))
	return dir
}

func TestPrivateStorage(t *testing.T) {
	ctx := t.Context()
	image := bytes.Repeat([]byte{0xbd}, imageSize)
	parent := temp(t)
	dir := filepath.Join(parent, "vault")
	if got, err := readImage(ctx, dir); got != nil || err != unavailable {
		t.Fatal("opened missing directory")
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatal("read created a directory")
	}
	must(t, publish(ctx, dir, image))
	for name, mode := range map[string]os.FileMode{dir: os.ModeDir | 0700, filepath.Join(dir, current): 0600} {
		info, err := os.Lstat(name)
		if err != nil || info.Mode() != mode {
			t.Fatal("storage permissions")
		}
	}
	if err := publish(ctx, dir, make([]byte, imageSize)); err != unavailable {
		t.Fatal("overwrote identity")
	}
	got, err := readImage(ctx, dir)
	if err != nil || !bytes.Equal(image, got) {
		t.Fatal("changed stored image")
	}
	// Exercise the kernel primitive directly after a destination appeared.
	must(t, os.WriteFile(filepath.Join(dir, staged), []byte("other"), 0600))
	d, err := os.Open(dir)
	must(t, err)
	defer d.Close()
	if install(d) {
		t.Fatal("renamed over an occupied name")
	}
	got, err = os.ReadFile(filepath.Join(dir, current))
	if err != nil || !bytes.Equal(image, got) {
		t.Fatal("existing bytes lost")
	}
	if got, err := readImage(ctx, dir); got != nil || err != unavailable {
		t.Fatal("ignored pending state")
	}
}

func TestStorageRefusals(t *testing.T) {
	ctx := t.Context()
	image := make([]byte, imageSize)
	deny := func(path string) {
		t.Helper()
		if err := publish(ctx, path, image); err != unavailable {
			t.Fatal("unexpected publication")
		}
		if got, err := readImage(ctx, path); err != unavailable || got != nil {
			t.Fatal("unexpected read")
		}
	}
	parent := temp(t)
	for _, path := range []string{"", "/", "relative", parent + "/.", parent + "//vault", parent + "/../vault",
		parent + "/missing/vault", parent + "/.GiT", parent + "/" + strings.Repeat("x", 1024)} {
		deny(path)
	}
	must(t, os.Chmod(parent, 0755))
	deny(parent + "/new")
	must(t, os.Mkdir(parent+"/existing", 0700))
	must(t, publish(ctx, parent+"/existing", image))
	must(t, os.Chmod(parent, 0777))
	deny(parent + "/existing")
	alias := filepath.Join(temp(t), "alias")
	real := temp(t)
	must(t, os.Symlink(real, alias))
	deny(alias)
	deny(alias + "/new")
	if names, err := os.ReadDir(real); err != nil || len(names) != 0 {
		t.Fatal("followed directory link")
	}
	for _, marker := range []string{".git", "HEAD", "objects", "refs"} {
		base := temp(t)
		must(t, os.Mkdir(base+"/private", 0700))
		must(t, publish(ctx, base+"/private/vault", image))
		must(t, os.WriteFile(filepath.Join(base, marker), nil, 0600))
		deny(base + "/private/vault")
		deny(base + "/private/new")
		if _, err := os.Lstat(base + "/private/new"); !os.IsNotExist(err) {
			t.Fatal("created inside repository")
		}
	}
	store := temp(t)
	must(t, os.Mkdir(store+"/.engram", 0700))
	must(t, os.WriteFile(store+"/.engram/root.yaml", nil, 0600))
	deny(store + "/new")
	for _, mode := range []os.FileMode{0755, 0710, 0500, os.ModeSticky | 0700} {
		dir := temp(t)
		must(t, publish(ctx, dir, image))
		must(t, os.Chmod(dir, mode))
		deny(dir)
		must(t, os.Chmod(dir, 0700))
	}
	for _, mode := range []os.FileMode{0644, 0610, 0400, 0700} {
		dir := temp(t)
		must(t, publish(ctx, dir, image))
		must(t, os.Chmod(filepath.Join(dir, current), mode))
		deny(dir)
	}
	target := filepath.Join(temp(t), "external")
	must(t, os.WriteFile(target, image, 0600))
	for _, makeEntry := range []func(string) error{
		func(s string) error { return os.Symlink(target, s) },
		func(s string) error { return os.Link(target, s) },
		func(s string) error { return syscall.Mkfifo(s, 0600) },
		func(s string) error { return os.Mkdir(s, 0700) },
		func(s string) error { return os.WriteFile(s, image[1:], 0600) },
		func(s string) error { return os.WriteFile(s, append(image, 0), 0600) },
	} {
		dir := temp(t)
		must(t, makeEntry(filepath.Join(dir, current)))
		deny(dir)
	}
	for _, name := range []string{staged, "unknown", ".git"} {
		dir := temp(t)
		must(t, os.WriteFile(filepath.Join(dir, name), image, 0600))
		deny(dir)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := publish(canceled, temp(t), image); err != unavailable {
		t.Fatal("ignored cancellation")
	}
}

func TestRevalidateLockedPath(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(temp(t), "vault")
	d, err := lock(path, true)
	must(t, err)
	defer d.close()
	if !d.only(ctx, "") {
		t.Fatal("expected an empty directory")
	}
	if err := publish(ctx, path, make([]byte, imageSize)); err != unavailable {
		t.Fatal("ignored lock")
	}
	must(t, os.Rename(path, path+".moved"))
	must(t, os.Mkdir(path, 0700))
	if d.only(ctx, "") {
		t.Fatal("accepted directory substitution")
	}
}

func TestConcurrentPublication(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(temp(t), "new")
	const count = 12
	results := make(chan byte, count)
	start := make(chan struct{})
	for i := byte(1); i <= count; i++ {
		go func() {
			<-start
			if publish(ctx, dir, bytes.Repeat([]byte{i}, imageSize)) == nil {
				results <- i
			} else {
				results <- 0
			}
		}()
	}
	close(start)
	var winner byte
	var successes int
	for range count {
		if i := <-results; i != 0 {
			winner = i
			successes++
		}
	}
	got, err := readImage(ctx, dir)
	if err != nil || successes != 1 || !bytes.Equal(got, bytes.Repeat([]byte{winner}, imageSize)) {
		t.Fatal("expected exactly one complete winning image")
	}
}
