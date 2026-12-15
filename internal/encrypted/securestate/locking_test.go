//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package securestate

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestLockAndLifetime(t *testing.T) {
	dir := home(t)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if s, err := Open(canceled, dir); s != nil || !errors.Is(err, context.Canceled) {
		t.Fatal("canceled open")
	}
	if s, err := Open(nil, dir); s != nil || err == nil {
		t.Fatal("nil context")
	}
	s := acquire(t, dir)
	must(t, s.Replace("state", nil, []byte("first")))
	// Taking and releasing other descriptors must leave the lock intact.
	path := filepath.Join(dir, "exchange")
	must(t, WritePrivate(path, []byte("exchange")))
	got, err := ReadPrivate(path)
	if err != nil || string(got) != "exchange" {
		t.Fatal("exchange while locked")
	}
	ctx, stop := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer stop()
	if second, err := Open(ctx, dir); second != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("lock was bypassed")
	}

	wait, release := context.WithTimeout(t.Context(), 5*time.Second)
	defer release()
	next := make(chan *Store, 1)
	go func() {
		store, _ := Open(wait, dir)
		next <- store
	}()
	select {
	case <-next:
		t.Fatal("opened while locked")
	case <-time.After(25 * time.Millisecond):
	}
	must(t, s.Replace("state", []byte("first"), []byte("last")))
	alias := *s
	must(t, alias.Close())
	must(t, s.Close())
	second := <-next
	if second == nil {
		t.Fatal("waiter did not acquire the released lock")
	}
	release()
	defer second.Close()
	expect(t, second, "state", []byte("last"))
	for _, closed := range []*Store{s, &alias, {}, nil} {
		if got, err := closed.Read("state"); got != nil || err == nil {
			t.Fatal("read through closed handle")
		}
		if err := closed.Replace("state", nil, []byte("bad")); err == nil {
			t.Fatal("write through closed handle")
		}
	}
}

func TestContendingWriters(t *testing.T) {
	s := acquire(t, home(t))
	old := []byte("initial")
	must(t, s.Replace("state", nil, old))
	for _, private := range []bool{false, true} {
		ready := make(chan struct{})
		winners := make(chan byte, 12)
		path := filepath.Join(s.Root(), "exchange")
		var wg sync.WaitGroup
		for i := range byte(cap(winners)) {
			wg.Go(func() {
				<-ready
				var err error
				if private {
					err = WritePrivate(path, []byte{i})
				} else {
					err = s.Replace("state", old, []byte{i})
				}
				if err == nil {
					winners <- i
				} else if !errors.Is(err, ErrConflict) {
					t.Error(err)
				}
			})
		}
		close(ready)
		wg.Wait()
		if len(winners) != 1 {
			t.Fatalf("got %d successful publications", len(winners))
		}
		want := []byte{<-winners}
		if private {
			got, err := ReadPrivate(path)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatal("exchange winner overwritten")
			}
		} else {
			expect(t, s, "state", want)
		}
	}
}

func TestProcessLockAndRestart(t *testing.T) {
	const env = "ENGRAM_SECURESTATE_TEST_HOME"
	if path := os.Getenv(env); path != "" {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		s, err := Open(ctx, path)
		switch os.Getenv("STEP") {
		case "locked":
			if s != nil || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("process bypassed lock")
			}
			return
		case "staged":
			must(t, err)
			s.d.ops.rename = func(int, string, string, bool) error {
				os.Exit(23)
				return nil
			}
		case "committed":
			must(t, err)
		default:
			t.Fatal("unknown child step")
		}
		must(t, s.Replace("state", []byte("old"), []byte("new")))
		os.Exit(24) // Skip Close and all deferred cleanup.
	}
	dir := home(t)
	exe, err := os.Executable()
	must(t, err)
	run := func(step string, code int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestProcessLockAndRestart$")
		cmd.Env = []string{env + "=" + dir, "STEP=" + step, "GORACE=atexit_sleep_ms=0"}
		err := cmd.Run()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
			t.Fatalf("unexpected child status at %s: %v", step, err)
		}
	}
	s := acquire(t, dir)
	must(t, s.Replace("state", nil, []byte("old")))
	run("locked", 0)
	must(t, s.Close())
	run("staged", 23)
	restarted := acquire(t, dir)
	expect(t, restarted, "state", []byte("old"))
	must(t, restarted.Close())
	run("committed", 24)
	expect(t, acquire(t, dir), "state", []byte("new"))
}
