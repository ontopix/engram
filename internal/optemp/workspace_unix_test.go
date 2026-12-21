//go:build darwin || linux

package optemp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// physical resolves t.TempDir (on macOS below /var -> /private/var).
func physicalTemp(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func withEnv(t *testing.T, os string, env map[string]string) {
	t.Helper()
	oldGetenv, oldGoos := getenv, goos
	getenv = func(name string) string { return env[name] }
	goos = os
	t.Cleanup(func() { getenv, goos = oldGetenv, oldGoos })
}

func withAvailable(t *testing.T, f func(string) (uint64, error)) {
	t.Helper()
	old := available
	available = f
	t.Cleanup(func() { available = old })
}

func mustOpen(t *testing.T, options Options) *Workspace {
	t.Helper()
	ws, err := Open(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = ws.Close(nil) })
	return ws
}

func TestExplicitRootIsPhysical(t *testing.T) {
	root := physicalTemp(t)
	link := filepath.Join(physicalTemp(t), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	ws := mustOpen(t, Options{Root: link})
	want := filepath.Join(root, parentName())
	if filepath.Dir(ws.Path()) != want {
		t.Fatalf("workspace %s is not below %s", ws.Path(), want)
	}
	if !strings.HasPrefix(filepath.Base(ws.Path()), "op-") {
		t.Fatalf("workspace name %q", ws.Path())
	}
	info, err := os.Stat(ws.Path())
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("workspace mode %v, %v", info.Mode(), err)
	}
	if ws.Budget() == 0 {
		t.Fatal("zero budget")
	}
}

func TestPlatformRoots(t *testing.T) {
	tmpdir, xdg := physicalTemp(t), physicalTemp(t)
	varTmp, err := physicalDir("/var/tmp")
	if err != nil {
		t.Skip("/var/tmp unavailable")
	}
	plenty := func(string) (uint64, error) { return 1 << 40, nil }
	tests := []struct {
		name  string
		goos  string
		env   map[string]string
		avail func(string) (uint64, error)
		want  string
	}{
		{"darwin TMPDIR", "darwin", map[string]string{"TMPDIR": tmpdir, "XDG_RUNTIME_DIR": xdg}, plenty, tmpdir},
		{"darwin without TMPDIR", "darwin", map[string]string{"XDG_RUNTIME_DIR": xdg}, plenty, varTmp},
		{"linux XDG", "linux", map[string]string{"TMPDIR": tmpdir, "XDG_RUNTIME_DIR": xdg}, plenty, xdg},
		{"linux XDG missing", "linux", map[string]string{"XDG_RUNTIME_DIR": filepath.Join(xdg, "absent")}, plenty, varTmp},
		{"linux XDG too small", "linux", map[string]string{"XDG_RUNTIME_DIR": xdg}, func(p string) (uint64, error) {
			if p == xdg {
				return 1 << 20, nil
			}
			return 1 << 40, nil
		}, varTmp},
		{"linux no XDG", "linux", map[string]string{"TMPDIR": tmpdir}, plenty, varTmp},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			withEnv(t, test.goos, test.env)
			withAvailable(t, test.avail)
			root, budget, err := selectRoot(Options{})
			if err != nil {
				t.Fatal(err)
			}
			if root != test.want {
				t.Fatalf("root %s, want %s", root, test.want)
			}
			if a, _ := test.avail(root); budget != a/16 {
				t.Fatalf("budget %d, want %d", budget, a/16)
			}
		})
	}
}

func TestTooLittleSpaceNeverSwitchesRoot(t *testing.T) {
	root := physicalTemp(t)
	withAvailable(t, func(string) (uint64, error) { return 16 * (1 << 20) * 15, nil })
	_, err := Open(context.Background(), Options{Root: root})
	var typed *Error
	if !errors.As(err, &typed) || typed.Kind != KindCapability || typed.Stage != "temporary storage" || !errors.Is(err, ErrTooSmall) {
		t.Fatalf("error %#v", err)
	}
	if _, statErr := os.Lstat(filepath.Join(root, parentName())); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("a refused root was used: %v", statErr)
	}
	// $TMPDIR too small on macOS fails too; /var/tmp is not tried.
	withEnv(t, "darwin", map[string]string{"TMPDIR": root})
	if _, err := Open(context.Background(), Options{}); KindOf(err) != KindCapability {
		t.Fatalf("darwin TMPDIR too small: %v", err)
	}
	if _, err := Open(context.Background(), Options{Root: filepath.Join(root, "absent")}); KindOf(err) != KindCapability {
		t.Fatalf("missing explicit root: %v", err)
	}
}

func TestPerUserParentRefusals(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, canonical string)
	}{
		{"other mode", func(t *testing.T, canonical string) {
			if err := os.Mkdir(canonical, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(canonical, 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"link", func(t *testing.T, canonical string) {
			target := t.TempDir()
			if err := os.Chmod(target, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, canonical); err != nil {
				t.Fatal(err)
			}
		}},
		{"file", func(t *testing.T, canonical string) {
			if err := os.WriteFile(canonical, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := physicalTemp(t)
			test.setup(t, filepath.Join(root, parentName()))
			canonical := filepath.Join(root, parentName())
			ws := mustOpen(t, Options{Root: root})
			parent := filepath.Dir(ws.Path())
			if parent == canonical || !strings.HasPrefix(filepath.Base(parent), parentName()+"-") {
				t.Fatalf("refused parent was used: %s", parent)
			}
			if !acceptable(parent) {
				t.Fatalf("fallback parent %s is not private", parent)
			}
			// The fallback is reused, so its stale workspaces stay sweepable.
			second := mustOpen(t, Options{Root: root})
			if filepath.Dir(second.Path()) != parent {
				t.Fatalf("second fallback %s differs from %s", filepath.Dir(second.Path()), parent)
			}
		})
	}
}

func TestPerUserParentOtherOwner(t *testing.T) {
	root := physicalTemp(t)
	real := os.Geteuid()
	old := geteuid
	t.Cleanup(func() { geteuid = old })
	// The directory belongs to the real uid; pretend to be another user.
	geteuid = func() int { return real + 1 }
	canonical := filepath.Join(root, parentName())
	if err := os.Mkdir(canonical, 0o700); err != nil {
		t.Fatal(err)
	}
	if acceptable(canonical) {
		t.Fatal("a directory owned by another uid was accepted")
	}
	if parent, err := userParent(root, false); err == nil {
		t.Fatalf("userParent accepted %s", parent)
	}
	geteuid = old
	if !acceptable(filepath.Join(root, "engram-"+strconv.Itoa(real+1))) {
		t.Fatal("the owner's own directory was refused")
	}
}

// holdLock opens the lock of dir on a second file description and holds it.
func holdLock(t *testing.T, dir string) *os.File {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestSweepRemovesOnlyUnlockedWorkspaces(t *testing.T) {
	root := physicalTemp(t)
	live := mustOpen(t, Options{Root: root})
	parent := filepath.Dir(live.Path())

	mk := func(name string, lock bool) string {
		dir := filepath.Join(parent, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "data"), []byte("plaintext"), 0o600); err != nil {
			t.Fatal(err)
		}
		if lock {
			if err := os.WriteFile(filepath.Join(dir, "lock"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	crashed := mk("op-crashed", true) // lock file left, no holder
	lockless := mk("op-lockless", false)
	held := mk("op-held", false)
	holdLock(t, held) // another process's live workspace
	debug := mk("debug-20260101T000000Z-abc", true)
	young := mk("new-young", true)
	old := mk("new-old", true)
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}

	removed, err := Sweep(Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if removed != 3 {
		t.Fatalf("removed %d, want 3", removed)
	}
	for _, gone := range []string{crashed, lockless, old} {
		if _, err := os.Lstat(gone); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s survived the sweep", gone)
		}
	}
	for _, kept := range []string{live.Path(), held, debug, young} {
		if _, err := os.Lstat(kept); err != nil {
			t.Errorf("%s was swept: %v", kept, err)
		}
	}
}

func TestOpenSweepsAndCloseRemoves(t *testing.T) {
	root := physicalTemp(t)
	first := mustOpen(t, Options{Root: root})
	parent := filepath.Dir(first.Path())
	// Simulate SIGKILL: the lock is released but the directory stays.
	_ = first.lock.Close()
	second := mustOpen(t, Options{Root: root})
	if _, err := os.Lstat(first.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale workspace survived the next Open")
	}
	kept, err := second.Close(nil)
	if err != nil || kept != "" {
		t.Fatalf("Close = %q, %v", kept, err)
	}
	entries, _ := os.ReadDir(parent)
	if len(entries) != 0 {
		t.Fatalf("parent not empty: %v", entries)
	}
	if again, err := second.Close(errors.New("late")); again != "" || err != nil {
		t.Fatal("Close is not idempotent")
	}
}

func TestDebugKeepsWorkspace(t *testing.T) {
	root := physicalTemp(t)
	var reported []string
	ctx := WithReporter(context.Background(), func(path string) { reported = append(reported, path) })
	ws, err := Open(ctx, Options{Root: root, Debug: true})
	if err != nil {
		t.Fatal(err)
	}
	stagingDir := physicalTemp(t)
	sibling := filepath.Join(stagingDir, ".engram-export-123")
	if err := os.WriteFile(sibling, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ws.RecordStaging(sibling); err != nil {
		t.Fatal(err)
	}
	if err := ws.RecordStaging(filepath.Join(stagingDir, "ordinary")); err == nil {
		t.Fatal("an ordinary file was recorded as staging")
	}
	tr := ws.Trace()
	tr.Stage("fetch")
	tr.Command([]string{"git", "-c", "http.extraHeader=Authorization: Basic c2VjcmV0", "fetch", "https://user:secret-token@example.com/x"},
		[]string{"ENGRAM_PASSWORD=hunter2"}, 1, time.Second)
	kept, err := ws.Close(errors.New("fetch failed"))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(kept) != filepath.Dir(ws.Path()) || !strings.HasPrefix(filepath.Base(kept), "debug-") {
		t.Fatalf("kept %s", kept)
	}
	if len(reported) != 1 || reported[0] != kept {
		t.Fatalf("reported %v", reported)
	}
	trace, err := os.ReadFile(filepath.Join(kept, "trace.log"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(trace)
	for _, want := range []string{"stage fetch", "exit=1", "ENGRAM_PASSWORD=<redacted>", "finish error: fetch failed"} {
		if !strings.Contains(text, want) {
			t.Errorf("trace lacks %q:\n%s", want, text)
		}
	}
	for _, secret := range []string{"hunter2", "secret-token", "c2VjcmV0"} {
		if strings.Contains(text, secret) {
			t.Errorf("trace contains %q:\n%s", secret, text)
		}
	}
	if !ProtectedStaging(Options{Root: root})[sibling] {
		t.Fatal("recorded staging sibling is not protected")
	}

	// The next invocation's sweep keeps it.
	mustOpen(t, Options{Root: root})
	if _, err := os.Stat(kept); err != nil {
		t.Fatal("debug directory was swept")
	}
	count, size, err := DebugReport(Options{Root: root})
	if err != nil || count != 1 || size == 0 {
		t.Fatalf("DebugReport = %d, %d, %v", count, size, err)
	}

	removed, err := CleanDebug(Options{Root: root})
	if err != nil || removed != 1 {
		t.Fatalf("CleanDebug = %d, %v", removed, err)
	}
	for _, gone := range []string{kept, sibling} {
		if _, err := os.Lstat(gone); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s survived CleanDebug", gone)
		}
	}
	if count, _, _ := DebugReport(Options{Root: root}); count != 0 {
		t.Fatalf("count after clean %d", count)
	}
}

func TestCleanDebugIgnoresForgedStagingEntries(t *testing.T) {
	root := physicalTemp(t)
	ws, err := Open(context.Background(), Options{Root: root, Debug: true})
	if err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(physicalTemp(t), "precious")
	if err := os.WriteFile(victim, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.Path(), "staging.txt"), []byte(victim+"\nrelative/.x.engram-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Close(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := CleanDebug(Options{Root: root}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatal("CleanDebug removed a file that is not a staging sibling")
	}
}

func TestWithSignalsClosesWorkspace(t *testing.T) {
	root := physicalTemp(t)
	ws, err := Open(context.Background(), Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	oldGrace, oldExit := SignalGrace, exit
	exited := make(chan int, 1)
	SignalGrace = 10 * time.Millisecond
	exit = func(code int) { exited <- code }
	t.Cleanup(func() { SignalGrace, exit = oldGrace, oldExit })

	ctx, stop := WithSignals(context.Background(), ws)
	defer stop()
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("SIGTERM did not cancel the context")
	}
	select {
	case code := <-exited:
		if code != 128+int(syscall.SIGTERM) {
			t.Fatalf("exit status %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not exit")
	}
	if _, err := os.Lstat(ws.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("workspace survived the signal")
	}
}

func TestWithSignalsStopBeforeGrace(t *testing.T) {
	ws := mustOpen(t, Options{Root: physicalTemp(t)})
	ctx, stop := WithSignals(context.Background(), ws)
	stop()
	if ctx.Err() == nil {
		t.Fatal("stop did not release the context")
	}
	if _, err := os.Stat(ws.Path()); err != nil {
		t.Fatal("stop closed the workspace")
	}
}
