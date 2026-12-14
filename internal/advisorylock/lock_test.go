package advisorylock

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestTryAcquireExcludesSecondHolderUntilRelease(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "locks", "operation.lock")
	first, err := TryAcquire(path, "sync")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := TryAcquire(path, "pull"); !errors.Is(err, ErrBusy) {
		t.Fatalf("second acquire = %v, want ErrBusy", err)
	}
	held, owner, err := Inspect(path)
	if err != nil || !held || owner == nil || owner.Operation != "sync" || owner.PID != os.Getpid() {
		t.Fatalf("inspect held = %t, %#v, %v", held, owner, err)
	}
	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	held, _, err = Inspect(path)
	if err != nil || held {
		t.Fatalf("inspect after release = %t, %v", held, err)
	}
	second, err := TryAcquire(path, "pull")
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	if err := second.Release(); err != nil {
		t.Fatal(err)
	}
	if err := second.Release(); err != nil {
		t.Fatalf("second release: %v", err)
	}
}

func TestAcquireWaitsForReleaseAndTimesOut(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "operation.lock")
	holder, err := TryAcquire(path, "holder")
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if _, err := Acquire(context.Background(), path, "waiter", 80*time.Millisecond); !errors.Is(err, ErrTimeout) || !errors.Is(err, ErrBusy) {
		t.Fatalf("timed-out acquire = %v", err)
	}
	if elapsed := time.Since(started); elapsed < 80*time.Millisecond {
		t.Fatalf("acquire gave up after %s", elapsed)
	}
	if _, err := Acquire(context.Background(), path, "waiter", 0); !errors.Is(err, ErrBusy) || errors.Is(err, ErrTimeout) {
		t.Fatalf("fail-fast acquire = %v", err)
	}
	go func() {
		time.Sleep(60 * time.Millisecond)
		_ = holder.Release()
	}()
	waiter, err := Acquire(context.Background(), path, "waiter", 5*time.Second)
	if err != nil {
		t.Fatalf("waiting acquire: %v", err)
	}
	_ = waiter.Release()
}

func TestAcquireStopsOnCancellation(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "operation.lock")
	holder, err := TryAcquire(path, "holder")
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(40 * time.Millisecond)
		cancel()
	}()
	if _, err := Acquire(ctx, path, "waiter", time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled acquire = %v", err)
	}
}

func TestInspectMissingLockIsUnheld(t *testing.T) {
	t.Parallel()
	held, owner, err := Inspect(filepath.Join(t.TempDir(), "absent.lock"))
	if err != nil || held || owner != nil {
		t.Fatalf("missing lock = %t, %#v, %v", held, owner, err)
	}
}

// TestLockIsReleasedWhenHolderProcessExits runs a helper process that takes
// the lock and exits without releasing it.
func TestLockIsReleasedWhenHolderProcessExits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "operation.lock")
	if os.Getenv("ADVISORYLOCK_HELPER_PATH") != "" {
		if _, err := TryAcquire(os.Getenv("ADVISORYLOCK_HELPER_PATH"), "crashed"); err != nil {
			os.Exit(3)
		}
		os.Exit(0)
	}
	command := exec.Command(os.Args[0], "-test.run=^TestLockIsReleasedWhenHolderProcessExits$")
	command.Env = append(os.Environ(), "ADVISORYLOCK_HELPER_PATH="+path)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("helper: %v\n%s", err, output)
	}
	held, owner, err := Inspect(path)
	if err != nil || held {
		t.Fatalf("lock still held after holder exit: %t, %v", held, err)
	}
	if owner == nil || owner.Operation != "crashed" {
		t.Fatalf("owner record = %#v", owner)
	}
	lock, err := TryAcquire(path, "next")
	if err != nil {
		t.Fatalf("acquire after holder exit: %v", err)
	}
	_ = lock.Release()
}
