//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"context"
	"crypto/sha256"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/checkout/host"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/offlinepull"
	"github.com/ontopix/engram/internal/gitraw"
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
