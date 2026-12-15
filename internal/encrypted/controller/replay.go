//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/checkout/host"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/offlinepull"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/hooks"
	"github.com/ontopix/engram/internal/pullflow"
)

// Stored only inside the sealed home checkpoint. Target deliberately refuses
// JSON and Git OIDs have private fields. Preserve their canonical spellings,
// including the original accepted tip, never the temporary private HEAD.
type retainedReplay struct {
	ID, Inventory          [32]byte
	Root, Branch, Original string
	Checkpoint             evidence.Checkpoint
	OperationID, Base      string
	Length                 int64
	Digest                 string
}

func retainReplay(t offlinepull.Target, r offlinepull.Result) retainedReplay {
	return retainedReplay{
		ID: r.Replay, Inventory: r.Inventory, Root: t.Root, Branch: t.Branch, Original: t.Original.String(),
		Checkpoint: t.Checkpoint, OperationID: t.OperationID, Base: t.Span.Base.String(),
		Length: t.Span.Length, Digest: t.Span.Digest,
	}
}

func (r retainedReplay) target() (offlinepull.Target, error) {
	t := offlinepull.Target{Scoped: true, Root: r.Root, Branch: r.Branch, Checkpoint: r.Checkpoint,
		OperationID: r.OperationID, Span: bundle.Range{Length: r.Length, Digest: r.Digest}}
	format := gitraw.ObjectFormat(r.Checkpoint.Inner)
	var err error
	if r.ID == [32]byte{} || r.Inventory == [32]byte{} || !identifier(r.OperationID, 32) ||
		!identifier(r.Digest, 64) || r.Length <= 0 || r.Length > bundle.SyntheticLimits().PackageBytes {
		return offlinepull.Target{}, ErrTrust
	}
	if t.Original, err = gitraw.ParseOID(format, r.Original); err != nil {
		return offlinepull.Target{}, ErrTrust
	}
	if t.Span.Tip, err = gitraw.ParseOID(format, r.Checkpoint.Tip); err != nil {
		return offlinepull.Target{}, ErrTrust
	}
	if r.Base != "" {
		if t.Span.Base, err = gitraw.ParseOID(format, r.Base); err != nil {
			return offlinepull.Target{}, ErrTrust
		}
	}
	return t, nil
}

// Capture the user's exact staged bytes independently of the bridge, before
// repository discovery, auditing or waiting for the operation lock. Both
// accepting and discarding a draft require this same request-time approval.
func replayIndex(root string) ([32]byte, error) {
	var zero [32]byte
	admin := filepath.Join(root, ".git")
	if path, err := filepath.EvalSymlinks(admin); err != nil || !filepath.IsAbs(root) || path != admin {
		return zero, ErrConflict
	}
	path := filepath.Join(admin, "index")
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || !host.Owned(before) || before.Size() <= 0 || before.Size() > 32<<20 {
		return zero, ErrConflict
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return zero, ErrConflict
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(info, before) {
		return zero, ErrConflict
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, before.Size()+1))
	after, statErr := os.Lstat(path)
	if err != nil || n != before.Size() || statErr != nil || !os.SameFile(before, after) ||
		!host.Owned(after) || after.Size() != n || !after.ModTime().Equal(before.ModTime()) {
		return zero, ErrConflict
	}
	return [32]byte(h.Sum(nil)), nil
}

func (s *session) resolveReplay(ctx context.Context) (Result, error) {
	if s.req.Action != "encrypted.pull" || s.req.Continue == s.req.Abort || s.state.Replay == nil {
		return Result{}, ErrConflict
	}
	if s.state.Pending != nil || s.state.Install != nil {
		return Result{}, ErrPending
	}
	index, err := replayIndex(s.state.Root)
	if err != nil {
		return Result{}, err
	}
	t, err := s.state.Replay.target()
	if err != nil {
		return Result{}, err
	}
	action := offlinepull.Continue
	if s.req.Abort {
		action = offlinepull.Abort
	}
	state, err := s.applyReplay(ctx, action, t, nil, index)
	if err != nil {
		return Result{}, err
	}
	return s.status(state), nil
}

func (s *session) applyReplay(ctx context.Context, action offlinepull.Action, t offlinepull.Target, v *bundle.Verified, index [32]byte) (string, error) {
	var saved retainedReplay
	resume := action != offlinepull.Integrate
	if resume {
		if s.state.Replay == nil || index == [32]byte{} || v != nil {
			return "", ErrConflict
		}
		saved = *s.state.Replay
	}
	b := s.binding()
	cp := t.Checkpoint
	if !t.Scoped || t.Root != s.state.Root || t.Branch != s.state.Branch ||
		cp.Root != s.state.Anchor.Pair || cp.Destination != hex.EncodeToString(b.Destination[:]) || cp.Ref != b.Ref ||
		cp.Outer != string(b.Format) || cp.Commit != s.state.Pin || cp.Record != s.state.Digest || !s.bound(ctx) {
		return "", ErrTrust
	}
	var local pullflow.EncryptedLab
	if action != offlinepull.Abort {
		registry, err := hooks.NewRegistry(s.req.Registry)
		if err != nil {
			return "", ErrCapability
		}
		local.Registry = registry
	}
	authorize := func(ctx context.Context, d offlinepull.Decision) error {
		if d.Action != action || d.Target != t || d.Replay != saved.ID ||
			s.state.Pin != cp.Commit || s.state.Digest != cp.Record || !s.bound(ctx) {
			return ErrTrust
		}
		if resume {
			current, err := replayIndex(t.Root)
			if err != nil || d.Index != index || current != index {
				return ErrConflict
			}
		}
		return ctx.Err()
	}
	guard := func(ctx context.Context, _ offlinepull.Decision) error {
		if s.state.Pending != nil || s.state.Install != nil || (s.state.Replay != nil) != resume ||
			resume && *s.state.Replay != saved {
			return ErrPending
		}
		current, err := s.store.Read(stateName)
		if err != nil || s.old == nil || !bytes.Equal(current, s.old) {
			return ErrTrust
		}
		return ctx.Err()
	}
	bridge := offlinepull.Bridge{Local: local, Authorize: authorize, Guard: guard, Final: authorize}
	var out offlinepull.Result
	var err error
	if resume {
		out, err = bridge.Resume(ctx, action, t, saved.ID, saved.Inventory)
	} else {
		out, err = bridge.Run(ctx, action, t, v, [32]byte{})
	}
	if err != nil {
		if err == offlinepull.ErrUncertain {
			return "", ErrPending
		}
		return "", ErrConflict
	}
	return s.finishReplay(action, t, out)
}

func (s *session) finishReplay(action offlinepull.Action, t offlinepull.Target, out offlinepull.Result) (string, error) {
	if out.Incoming != t.Span.Tip || out.Outer.String() != t.Checkpoint.Commit || !out.Head.Valid() {
		return "", ErrConflict
	}
	switch pullflow.State(out.State) {
	case pullflow.Conflict, pullflow.Rejected:
		if action == offlinepull.Abort || out.Replay == [32]byte{} || out.Inventory == [32]byte{} {
			return "", ErrConflict
		}
		// A continuation may stop again. Replace the ID and the target
		// together, without clearing the prior record in between.
		next := retainReplay(t, out)
		s.state.Replay = &next
		if s.save() != nil {
			return "", ErrPending
		}
		return "", ErrConflict
	case pullflow.UpToDate:
		if action != offlinepull.Integrate || out.Head != t.Original {
			return "", ErrConflict
		}
	case pullflow.FastForwarded:
		if action != offlinepull.Integrate || out.Head != out.Incoming {
			return "", ErrConflict
		}
	case pullflow.Replayed:
		if action != offlinepull.Integrate && action != offlinepull.Continue {
			return "", ErrConflict
		}
	case pullflow.Aborted:
		if action != offlinepull.Abort || out.Head != t.Original {
			return "", ErrConflict
		}
	default: // Includes unrelated-history and future unknown states.
		return "", ErrConflict
	}
	if out.Replay != [32]byte{} || out.Inventory != [32]byte{} {
		return "", ErrConflict
	}
	if action != offlinepull.Integrate {
		previous := s.state.Replay
		s.state.Replay = nil
		if s.save() != nil {
			s.state.Replay = previous
			return "", ErrPending
		}
	}
	return out.State, nil
}
