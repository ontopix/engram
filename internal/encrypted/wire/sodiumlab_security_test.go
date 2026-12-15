//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package wire

import (
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func privateLabDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestSodiumLabProcessFailures(t *testing.T) {
	// Test the pipe boundary in isolation. Deliberately malformed responders
	// are local test scripts. The actual validator rejects scripts even pinned.
	for name, body := range map[string]string{
		"no reply":         "exit 0",
		"extra output":     "printf 11",
		"trailing newline": "printf '1\\n'",
		"unknown reply":    "printf x",
		"diagnostic":       "printf 1; printf private-marker >&2",
		"nonzero exit":     "printf 1; exit 1",
		"timeout":          "printf 1; exec /bin/sleep 10",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(privateLabDir(t), "synthetic")
			script := []byte("#!/bin/sh\n" + body + "\n")
			if err := os.WriteFile(path, script, 0500); err != nil {
				t.Fatal(err)
			}
			if _, err := pinnedLabImage(path, sha256.Sum256(script)); err != ErrCapability {
				t.Fatal("script treated as native")
			}
			timeout := 2 * time.Second
			if name == "timeout" {
				timeout = 750 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			if err := runLabPoint(ctx, path, publicKey(public(rootKey))); err != ErrCapability {
				t.Fatalf("expected redacted capability error, got %v", err)
			}
			if name == "timeout" && ctx.Err() != context.DeadlineExceeded {
				t.Fatal("did not exercise timeout")
			}
			if name != "timeout" && ctx.Err() != nil {
				t.Fatal("deadline masked a protocol failure")
			}
		})
	}
}

func TestSodiumLabManagedDirectory(t *testing.T) {
	base := privateLabDir(t)
	leaf := filepath.Join(base, "private", "tools")
	if err := os.MkdirAll(leaf, 0700); err != nil {
		t.Fatal(err)
	}
	if !labDirectory(leaf) {
		t.Fatal("rejected physical private directory")
	}
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(filepath.Dir(leaf), alias); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", ".", "/", "tools", leaf + "/.", filepath.Join(alias, "tools")} {
		if labDirectory(path) {
			t.Fatal("accepted relative or aliased directory")
		}
	}
	for _, name := range []string{".git", "HEAD", "objects", "refs"} {
		marker := filepath.Join(base, name)
		if err := os.Mkdir(marker, 0700); err != nil {
			t.Fatal(err)
		}
		if labDirectory(leaf) {
			t.Fatal("accepted Git ancestor", name)
		}
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Dir(leaf), 0777); err != nil {
		t.Fatal(err)
	}
	if labDirectory(leaf) {
		t.Fatal("accepted insecure ancestor")
	}
}

func TestSodiumLabRepeatedPoints(t *testing.T) {
	key := publicKey(public(rootKey))
	makePoints := func() *labPoints { return &labPoints{accepted: make(map[publicKey]bool)} }
	set := makePoints()
	runs := 0
	run := func() error { runs++; return nil }
	for _, want := range []error{ErrCapability, ErrKey} {
		if err := set.check(key, func() error { return want }); err != want {
			t.Fatal(err)
		}
	}
	for range 4 {
		if err := set.check(key, run); err != nil {
			t.Fatal(err)
		}
	}
	if runs != 1 || makePoints().check(key, run) != nil || runs != 2 {
		t.Fatal("expected one successful check per validator")
	}
	var group sync.WaitGroup
	for i := range 12 {
		group.Go(func() {
			if err := set.check(publicKey{byte(i)}, func() error { return nil }); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	for i := range maxLabPoints + 1 {
		if err := set.check(publicKey{byte(i), byte(i >> 8)}, run); err != nil {
			t.Fatal(err)
		}
	}
	if len(set.accepted) != maxLabPoints {
		t.Fatal("unbounded cache")
	}
}

func TestSodiumLabRequiresNativeProvider(t *testing.T) {
	key := public(rootKey)
	path := filepath.Join(privateLabDir(t), "point")
	image := []byte("#!/bin/sh\nprintf 1\n")
	if err := os.WriteFile(path, image, 0500); err != nil {
		t.Fatal(err)
	}
	pin := sha256.Sum256(image)
	if err := SodiumLabValidator(t.Context(), path, pin, time.Second).Validate(key); err != ErrCapability {
		t.Fatal("ordinary builds must reject even a pinned script")
	}
}
