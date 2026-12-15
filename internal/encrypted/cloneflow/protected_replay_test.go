//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/decisionhold"
	"github.com/ontopix/engram/internal/encrypted/offlinepull"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/pullflow"
)

func TestGuardedAlreadySatisfiedReplay(t *testing.T) {
	exerciseIncrement(t, "sha1", "sha256", "guarded-replay")
}

// Two independent writers make identical file changes with distinct Git
// commits. A replay could otherwise discard the first writer's decision as
// already satisfied. The real guard must run before import or any rewrite.
func guardAlreadySatisfiedReplay(t *testing.T, w *incrementalWriter, host *incrementHost, published publication) {
	t.Helper()
	ctx, j, f := t.Context(), w.decisions, host.f
	base := published.release.Result
	s, err := j.Read(ctx)
	must(t, err)
	reservation, err := j.Reserve(ctx, s.Generation, guardedDecision(base), base.Tip)
	must(t, err)
	tip := incrementWithMessage(t, f, "Private update by an authorized restored writer", "Independent protected decision")
	held, err := reservation.Bind(ctx, tip.String())
	must(t, err)

	next := publishFromSecondWriter(t, f, published, base, host.administration)
	if next.Tip == tip.String() {
		t.Fatal("expected distinct inner commits")
	}
	read, _, err := w.observe(ctx)
	must(t, err)
	if read.Checkpoint != next || read.Data == nil {
		t.Fatal("missing authenticated independent update")
	}
	raw, err := gitraw.AuditLineage(ctx, read.Data, read.Data.Range().Tip)
	must(t, err)
	if !raw.Complete || len(raw.Findings) != 0 || len(raw.Commits) < 2 ||
		raw.Commits[len(raw.Commits)-1].Commit.Tree.String() != strings.TrimSpace(string(git(t, f.origin, "rev-parse", "HEAD^{tree}"))) {
		t.Fatal("the two changes must produce identical trees")
	}
	before, err := w.acquisition.Read(ctx)
	must(t, err)
	idx := filepath.Join(f.origin, ".git", "index")
	index, err := os.ReadFile(idx)
	must(t, err)
	object := filepath.Join(f.origin, ".git", "objects", next.Tip[:2], next.Tip[2:])
	if _, err := os.Lstat(object); !os.IsNotExist(err) {
		t.Fatal("remote commit was already installed")
	}
	target := offlinepull.Target{Root: f.origin, Branch: host.pin.Branch, Original: tip, Checkpoint: next,
		OperationID: read.Data.OperationID(), Span: read.Data.Range()}
	var checked bool
	authority := func(ctx context.Context, d offlinepull.Decision) error {
		if d.Target != target || d.Action != offlinepull.Integrate || !exactObservation(before, read) ||
			d.Common.String() != base.Tip || len(d.Transform) != 1 || d.Transform[0] != tip {
			return ErrTrust
		}
		return ctx.Err()
	}
	b := offlinepull.Bridge{Local: pullflow.EncryptedLab{}, Authorize: authority,
		Guard: func(ctx context.Context, d offlinepull.Decision) error {
			err := j.Guard(ctx, d)
			checked = errors.Is(err, decisionhold.ErrBlocked)
			return err
		},
		Final: func(context.Context, offlinepull.Decision) error {
			t.Fatal("protected replay reached dispatch")
			return ErrTrust
		}}
	_, err = b.Run(ctx, offlinepull.Integrate, target, read.Data, [32]byte{})
	if !errors.Is(err, offlinepull.ErrGuard) || !checked {
		t.Fatalf("replay did not stop at the durable decision: %v", err)
	}
	current, err := j.Read(ctx)
	must(t, err)
	after, err := os.ReadFile(idx)
	must(t, err)
	if current.Generation != held.Generation || current.Hold != held.Hold || !current.Active() || !bytes.Equal(index, after) {
		t.Fatal("blocked replay modified the index or released protected work")
	}
	if _, err := os.Lstat(object); !os.IsNotExist(err) {
		t.Fatal("protected replay imported the remote commit")
	}
	checkClean(t, f.origin, tip.String())
	must(t, w.reader.CheckHead(ctx, next))
}
