//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package clonejournal

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/wire"
)

// A subprocess receives only generated fixtures. The parent retains its
// latest seal outside the child and independently of the local state file.
func TestProcessExitDuringReceive(t *testing.T) {
	const crash = 41
	if mode := os.Getenv("CLONEJOURNAL_CHILD"); mode != "" {
		var fixture struct {
			Pin  Pin
			Seal Seal
		}
		must(t, json.Unmarshal([]byte(os.Getenv("CLONEJOURNAL_INPUT")), &fixture))
		dir, err := os.Getwd()
		must(t, err)
		anchor := &slot{seal: fixture.Seal}
		j := Journal{Dir: dir, Pin: fixture.Pin, Anchor: anchor, Now: func(context.Context) (int64, error) { return 100, nil }}
		if mode == "locked" {
			_, err = j.Read(t.Context())
			want(t, err, ErrChanged)
			return
		}
		_, err = j.Receive(t.Context(), fixture.Seal.Generation, func(ctx context.Context, _ wire.RestrictiveFloor, k Keep) (Audit, error) {
			a, _, path, _ := update(j.Pin.Minimum)
			must(t, k(a, path[:2]))
			latest, err := anchor.Load(ctx)
			must(t, err)
			must(t, json.NewEncoder(os.Stdout).Encode(latest))
			os.Exit(crash) // No deferred cleanup or final audit.
			return Audit{}, privateFailure
		})
		t.Fatalf("child did not exit at crash boundary: %v", err)
	}
	j := fixture(t, false)
	s := observed(t, j)
	child := func(mode string) *exec.Cmd {
		exe, err := os.Executable()
		must(t, err)
		seal, err := j.Anchor.Load(t.Context())
		must(t, err)
		input, err := json.Marshal(struct {
			Pin  Pin
			Seal Seal
		}{j.Pin, seal})
		must(t, err)
		cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestProcessExitDuringReceive$")
		cmd.Dir = j.Dir
		cmd.Env = []string{"CLONEJOURNAL_CHILD=" + mode, "CLONEJOURNAL_INPUT=" + string(input)}
		return cmd
	}
	_, err := j.Receive(t.Context(), s.Generation, func(context.Context, wire.RestrictiveFloor, Keep) (Audit, error) {
		if out, err := child("locked").CombinedOutput(); err != nil {
			t.Fatalf("process lock: %s (%v)", out, err)
		}
		return Audit{}, privateFailure
	})
	want(t, err, ErrInvalid)
	out, err := child("crash").Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != crash {
		t.Fatalf("unexpected child exit: %s (%v)", out, err)
	}
	var external Seal
	must(t, json.Unmarshal(out, &external))
	j.Anchor = &slot{seal: external}
	after := read(t, j)
	if !after.Receiving || after.Observed != s.Observed || len(after.Holds) != 1 || !after.Holds[0].PreventiveOnly {
		t.Fatal("crash lost hold or promoted observation")
	}
	_, err = j.BeginInstall(t.Context(), after.Generation, short("unsafe install"))
	want(t, err, ErrBlocked)
}

func TestCancellationAndFailedHoldWrite(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	j := fixture(t, false)
	before := observed(t, j)
	cancel()
	_, err := j.BeginInstall(ctx, before.Generation, short("cancelled"))
	want(t, err, context.Canceled)
	if read(t, j).Generation != before.Generation {
		t.Fatal("pre-cancel changed state")
	}
	_, err = j.Receive(t.Context(), before.Generation, func(_ context.Context, _ wire.RestrictiveFloor, k Keep) (Audit, error) {
		// Interrupt the stage before it can record this authenticated hold.
		must(t, os.Chmod(j.Dir, 0500))
		a, _, path, _ := update(j.Pin.Minimum)
		want(t, k(a, path[:2]), ErrStorage)
		must(t, os.Chmod(j.Dir, 0700))
		// Even a callback ignoring the failure cannot report success.
		return audited(j.Pin.Minimum), nil
	})
	want(t, err, ErrStorage)
	s := read(t, j)
	if !s.Receiving || s.Observed != before.Observed {
		t.Fatal("missing receive fence")
	}
	_, err = j.Receive(t.Context(), s.Generation, func(context.Context, wire.RestrictiveFloor, Keep) (Audit, error) {
		t.Fatal("resumed without reconciling missing evidence")
		return Audit{}, nil
	})
	want(t, err, ErrBlocked)
}

func TestTrustedTimeDuringIndependentCheck(t *testing.T) {
	j := fixture(t, true)
	s := prepared(t, j)
	clock := int64(100)
	j.Now = func(context.Context) (int64, error) { return clock, nil }
	_, err := j.Expose(t.Context(), s.Generation, func(ctx context.Context, p Pin, c Creation, r Release) (Comparison, error) {
		clock = 150 // Expiry is exclusive, including time spent in the check.
		return compare(ctx, p, c, r)
	})
	want(t, err, ErrTime)
	s = read(t, j)
	if s.TimeFloor != clock || s.ExposedAt != 0 {
		t.Fatal("lost time floor or exposure on expiry")
	}
	clock--
	_, err = j.Expose(t.Context(), s.Generation, compare)
	want(t, err, ErrTime)
	j.Now = func(context.Context) (int64, error) { return 0, privateFailure }
	_, err = j.Expose(t.Context(), s.Generation, compare)
	want(t, err, ErrTime)
}
