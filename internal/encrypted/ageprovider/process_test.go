//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package ageprovider

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Only the process plumbing is simulated. This helper is not selectable
// through Open and never claims to perform encryption or authentication.
func TestProcessProbe(t *testing.T) {
	if len(os.Args) < 5 || os.Args[2] != "--" || os.Args[3] != "probe" {
		return
	}
	switch os.Args[4] {
	case "isolation":
		private, err := os.Open(keyFD)
		if err != nil {
			os.Exit(2)
		}
		fi, err := private.Stat()
		if err != nil || fi.Mode()&os.ModeNamedPipe == 0 {
			os.Exit(2)
		}
		b, err := io.ReadAll(private)
		if err != nil || string(b) != "private-synthetic-marker" {
			os.Exit(2)
		}
		payload, err := io.ReadAll(os.Stdin)
		if err != nil || string(payload) != "synthetic-payload" {
			os.Exit(2)
		}
		if strings.Contains(strings.Join(os.Args, " "), string(b)) ||
			strings.Contains(strings.Join(os.Environ(), " "), string(b)) ||
			os.Getenv("PATH") != "" || os.Getenv("HOME") != "" || os.Getenv("GOTRACEBACK") != "none" {
			os.Exit(2)
		}
		if cwd, err := os.Getwd(); err != nil || cwd != "/" {
			os.Exit(2)
		}
		if tty, err := os.Open("/dev/tty"); err == nil {
			tty.Close()
			os.Exit(2)
		}
		fmt.Fprint(os.Stdout, "isolated")
	case "late-failure":
		fmt.Fprint(os.Stdout, "early private output")
		fmt.Fprint(os.Stderr, "private-synthetic-marker")
		os.Exit(1)
	case "excess":
		os.Stdout.Write(make([]byte, 8192))
	case "diagnostics":
		os.Stderr.Write(make([]byte, maxDiagnostics+1))
	case "timeout":
		time.Sleep(time.Minute)
	default:
		os.Exit(2)
	}
	os.Exit(0)
}

func TestSimulatedProcess(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal("missing test executable")
	}
	t.Setenv("HOME", "private-synthetic-marker")
	t.Setenv("PATH", "private-synthetic-marker")
	t.Setenv("SSH_AUTH_SOCK", "private-synthetic-marker")
	t.Setenv("GOTRACEBACK", "all")
	for _, tc := range []struct {
		name string
		want error
	}{
		{"isolation", nil}, {"late-failure", ErrAuthentication}, {"excess", ErrLimit}, {"diagnostics", ErrLimit}, {"timeout", ErrCanceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wait := 5 * time.Second
			if tc.name == "timeout" {
				wait = 100 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(t.Context(), wait)
			defer cancel()
			cmd := command(ctx, exe, "-test.run=^TestProcessProbe$", "--", "probe", tc.name)
			var key []byte
			if tc.name == "isolation" {
				key = []byte("private-synthetic-marker")
				cmd.Stdin = bytes.NewReader([]byte("synthetic-payload"))
			}
			if tc.name == "timeout" {
				// The child never reads this oversized pipe.
				key = make([]byte, 512<<10)
			}
			out, err := invoke(ctx, cmd, key, 128, ErrAuthentication)
			if err != tc.want || (err != nil && out != nil) || (err == nil && string(out) != "isolated") {
				t.Fatalf("unexpected process result (%T, %d bytes)", err, len(out))
			}
			if cmd.ProcessState == nil {
				t.Fatal("child was not reaped")
			}
		})
	}
}

func TestManagedDirectory(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	leaf := filepath.Join(base, "private", "age")
	if err := os.MkdirAll(leaf, 0700); err != nil {
		t.Fatal(err)
	}
	if !privateDirectory(leaf) {
		t.Fatal("private physical path rejected")
	}
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(filepath.Dir(leaf), alias); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", ".", "/", "age", leaf + "/.", filepath.Join(alias, "age")} {
		if privateDirectory(path) {
			t.Fatal("accepted relative or aliased path")
		}
	}
	for _, name := range []string{".git", "HEAD", "objects", "refs"} {
		marker := filepath.Join(base, name)
		if err := os.WriteFile(marker, []byte("marker"), 0600); err != nil {
			t.Fatal(err)
		}
		if privateDirectory(leaf) {
			t.Fatal("accepted Git ancestor", name)
		}
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(leaf, 0755); err != nil {
		t.Fatal(err)
	}
	if privateDirectory(leaf) {
		t.Fatal("accepted shared provider directory")
	}
	if err := os.Chmod(leaf, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(leaf), 0777); err != nil {
		t.Fatal(err)
	}
	if privateDirectory(leaf) {
		t.Fatal("accepted writable ancestor")
	}
}

func TestNativeExecutableReplacement(t *testing.T) {
	src := native(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []binary{age, keygen} {
		data, err := os.ReadFile(filepath.Join(src.dir, tool.name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, tool.name), data, 0500); err != nil {
			t.Fatal(err)
		}
	}
	p, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []binary{age, keygen} {
		path := filepath.Join(dir, tool.name)
		reject := func() {
			t.Helper()
			out, err := p.run(t.Context(), tool, []string{"--version"}, nil, nil, 32, ErrCapability)
			if err != ErrCapability || out != nil {
				t.Fatal("unsafe or changed provider accepted")
			}
		}
		if err := os.Chmod(path, 0700); err != nil {
			t.Fatal(err)
		}
		reject()
		if err := os.Chmod(path, 0500); err != nil {
			t.Fatal(err)
		}
		alias := path + ".alias"
		if err := os.Link(path, alias); err != nil {
			t.Fatal(err)
		}
		reject()
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(alias, path); err != nil {
			t.Fatal(err)
		}
		reject()
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		bad, err := os.ReadFile(alias)
		if err != nil {
			t.Fatal(err)
		}
		bad[len(bad)-1] ^= 1
		if err := os.WriteFile(path, bad, 0500); err != nil {
			t.Fatal(err)
		}
		reject()
	}
}
