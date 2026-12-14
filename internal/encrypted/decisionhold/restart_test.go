//go:build darwin && arm64 && !ios

package decisionhold

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/datajournal"
)

// Only the parent can accept the new seal. The child exits at the first
// observation without returning to E6, running defers or writing an intent.
type remoteSlot struct {
	*slot
	in *json.Decoder
}

func (a remoteSlot) CompareAndSwap(ctx context.Context, old, next seal) error {
	var accepted seal
	if json.NewEncoder(os.Stdout).Encode([2]seal{old, next}) != nil || a.in.Decode(&accepted) != nil || accepted != next {
		return private
	}
	return a.slot.CompareAndSwap(ctx, old, next)
}

func TestProcessExitAtFirstObservation(t *testing.T) {
	const stopped = 43
	if os.Getenv("HOLD_CHILD") == "1" {
		dir, err := os.Getwd()
		must(t, err)
		f := fixtureAt(t, dir)
		in := json.NewDecoder(os.Stdin)
		must(t, in.Decode(&f.data.key))
		must(t, in.Decode(&f.holds.key))
		j := f.open(t)
		j.Anchor = remoteSlot{&f.holds, in}
		_, err = j.Prepare(t.Context(), 1, 1, f.r, func(context.Context, datajournal.Pin, datajournal.Request) (datajournal.Proposal, error) {
			if f.state(t).Hold.Request == f.r {
				os.Exit(stopped)
			}
			return datajournal.Proposal{}, private
		})
		t.Fatalf("missed interruption: %v", err)
	}

	f := newFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	exe, err := os.Executable()
	must(t, err)
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestProcessExitAtFirstObservation$")
	cmd.Dir = filepath.Dir(f.root)
	cmd.Env = []string{"HOLD_CHILD=1"}
	in, err := cmd.StdinPipe()
	must(t, err)
	out, err := cmd.StdoutPipe()
	must(t, err)
	must(t, cmd.Start())
	send := json.NewEncoder(in)
	must(t, send.Encode(f.data.key))
	must(t, send.Encode(f.holds.key))
	var swap [2]seal
	must(t, json.NewDecoder(out).Decode(&swap))
	must(t, f.holds.CompareAndSwap(ctx, swap[0], swap[1]))
	must(t, send.Encode(f.holds.key))
	var exit *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &exit) || exit.ExitCode() != stopped {
		t.Fatalf("unexpected child exit: %v", err)
	}
	j := f.open(t)
	data, err := j.Data.Read(ctx)
	must(t, err)
	if len(data.Attempts) != 0 || f.state(t).Hold.Request != f.r {
		t.Fatal("wrong recovery boundary")
	}
	f.blocked(t)
}
