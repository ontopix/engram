//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/advisorylock"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/checkout/host"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/offlinepull"
	"github.com/ontopix/engram/internal/encrypted/plainblock"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/hooks"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/pullflow"
	"github.com/ontopix/engram/internal/syncstate"
)

func identity(root string) string {
	var ids []string
	for _, p := range []string{root, filepath.Join(root, ".git")} {
		f, err := os.Open(p)
		if err != nil {
			return ""
		}
		info, err := f.Stat()
		if err != nil || !info.IsDir() || !host.Local(f) {
			f.Close()
			return ""
		}
		id := host.Identity(f, info)
		f.Close()
		if id == "" {
			return ""
		}
		ids = append(ids, id)
	}
	return hash([]byte(strings.Join(ids, "\x00")))
}

func (s *session) mark(ctx context.Context) error {
	var random [32]byte
	rand.Read(random[:])
	s.state.Marker = hex.EncodeToString(random[:])
	s.state.Checkout = identity(s.state.Root)
	if s.state.Checkout == "" || plainblock.Mark(ctx, s.state.Root, s.state.Marker) != nil {
		return ErrConflict
	}
	return nil
}

func (s *session) bound(ctx context.Context) bool {
	st := s.state
	return st.Root != "" && st.Checkout != "" && st.Checkout == identity(st.Root) && plainblock.Check(ctx, st.Root, st.Marker) == nil
}

func (s *session) lease(ctx context.Context) (*advisorylock.Lock, error) {
	if plainblock.ValidSource(ctx, s.state.Root) != nil {
		return nil, ErrConflict
	}
	lock, err := advisorylock.Acquire(ctx, syncstate.OperationLockPath(filepath.Join(s.state.Root, ".git")), "scoped-transport", 15*time.Second)
	if err != nil {
		return nil, ErrConflict
	}
	return lock, nil
}

func (s *session) accepted(ctx context.Context, initial bool) (gitraw.OID, error) {
	if !initial && !s.bound(ctx) {
		return gitraw.OID{}, ErrConflict
	}
	store, err := managedread.Open(ctx, s.state.Root)
	if err != nil {
		return gitraw.OID{}, ErrConflict
	}
	repo := store.Repository()
	if repo.Root != s.state.Root || repo.Head == nil || !strings.HasPrefix(repo.HeadRef, "refs/heads/") ||
		strings.HasPrefix(repo.HeadRef, "refs/heads/engram-pull/") || pullflow.RequireIdle(repo) != nil {
		return gitraw.OID{}, ErrConflict
	}
	if initial {
		s.state.Branch = repo.HeadRef
	}
	if repo.HeadRef != s.state.Branch {
		return gitraw.OID{}, ErrConflict
	}
	status, err := store.Status(ctx)
	if err != nil || status.Replay != nil || len(status.Staged) != 0 || len(status.Unstaged) != 0 {
		return gitraw.OID{}, ErrConflict
	}
	return *repo.Head, nil
}

func (s *session) install(ctx context.Context, v *bundle.Verified) (Result, error) {
	s.state.Root = s.req.To
	s.state.Branch = "refs/heads/main"
	prepared, err := checkout.Stage(ctx, v, v.Range(), s.state.Root, s.state.Branch)
	if err != nil {
		return Result{}, ErrConflict
	}
	receipt := prepared.Receipt()
	s.state.Install = &receipt
	if s.save() != nil {
		_ = prepared.Abort(ctx)
		return Result{}, ErrPending
	}
	if err = prepared.Install(ctx); err != nil {
		return Result{}, ErrPending
	}
	return s.finishInstall(ctx, v, s.req.Name, s.req.Email)
}

func (s *session) finishInstall(ctx context.Context, v *bundle.Verified, name, email string) (Result, error) {
	st := &s.state
	if st.Install == nil || checkout.VerifyInstalled(ctx, st.Root, st.Branch, v.Range(), *st.Install) != nil {
		return Result{}, ErrPending
	}
	if name != "" && pullflow.PrepareEncryptedWriter(ctx, st.Root, name, email) != nil {
		return Result{}, ErrPending
	}
	if s.mark(ctx) != nil {
		return Result{}, ErrPending
	}
	st.Install = nil
	if err := s.save(); err != nil {
		return Result{}, err
	}
	return s.status("cloned"), nil
}

func (s *session) integrate(ctx context.Context, p publication, v *bundle.Verified) error {
	original, err := s.accepted(ctx, false)
	if err != nil {
		return err
	}
	binding := evidence.Binding{Channel: p.Channel, Root: s.state.Anchor.Pair, Destination: p.Destination, Ref: p.Ref,
		Outer: string(s.binding().Format), Inner: string(v.Range().Format())}
	cp := evidence.Checkpoint{Binding: binding, Sequence: int64(p.Number), Revision: int64(p.Number), Epoch: int64(p.Number),
		Record: p.digest, Policy: p.binding().Policy, Commit: p.id, Tip: v.Range().Tip.String()}
	t := offlinepull.Target{Scoped: true, Root: s.state.Root, Branch: s.state.Branch, Original: original, Checkpoint: cp, OperationID: v.OperationID(), Span: v.Range()}
	registry, err := hooks.NewRegistry(s.req.Registry)
	if err != nil {
		return ErrCapability
	}
	// One explicitly requested integration, bound to the exact authenticated
	// target and this locked home. There are no background grants or holds.
	authorize := func(ctx context.Context, d offlinepull.Decision) error {
		if d.Action != offlinepull.Integrate || d.Target != t || s.state.Pin != p.id || s.state.Digest != p.digest || !s.bound(ctx) {
			return ErrTrust
		}
		return ctx.Err()
	}
	guard := func(ctx context.Context, d offlinepull.Decision) error {
		if s.state.Pending != nil || s.state.Install != nil {
			return ErrPending
		}
		return ctx.Err()
	}
	bridge := offlinepull.Bridge{Local: pullflow.EncryptedLab{Registry: registry}, Authorize: authorize, Guard: guard, Final: authorize}
	result, err := bridge.Run(ctx, offlinepull.Integrate, t, v, [32]byte{})
	if err != nil || result.Replay != [32]byte{} {
		return ErrConflict
	}
	return nil
}
