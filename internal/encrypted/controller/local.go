//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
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
	if err != nil || status.Replay != nil {
		return gitraw.OID{}, ErrConflict
	}
	if len(status.Staged) != 0 || len(status.Unstaged) != 0 {
		return gitraw.OID{}, errDraft
	}
	return *repo.Head, nil
}

func (s *session) integrate(ctx context.Context, p publication, v *bundle.Verified) error {
	return s.integrateTip(ctx, p, v, gitraw.OID{})
}

func (s *session) integrateTip(ctx context.Context, p publication, v *bundle.Verified, original gitraw.OID) error {
	if s.state.Replay != nil || s.state.Pending != nil || s.state.Install != nil {
		return ErrPending
	}
	if v == nil || s.req.Continue || s.req.Abort {
		return ErrConflict
	}
	if !original.Valid() {
		var err error
		original, err = s.accepted(ctx, false)
		if err != nil {
			return err
		}
	}
	binding := evidence.Binding{Channel: p.Channel, Root: s.state.Anchor.Pair, Destination: p.Destination, Ref: p.Ref,
		Outer: string(s.binding().Format), Inner: string(v.Range().Format())}
	cp := evidence.Checkpoint{Binding: binding, Sequence: int64(p.Number), Revision: int64(p.Number), Epoch: int64(p.Number),
		Record: p.digest, Policy: p.binding().Policy, Commit: p.id, Tip: v.Range().Tip.String()}
	t := offlinepull.Target{Scoped: true, Root: s.state.Root, Branch: s.state.Branch, Original: original, Checkpoint: cp, OperationID: v.OperationID(), Span: v.Range()}
	_, err := s.applyReplay(ctx, offlinepull.Integrate, t, v, [32]byte{})
	return err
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
	if action == offlinepull.Integrate {
		s.integrated = out.Head
	} else {
		previous := s.state.Replay
		s.state.Replay = nil
		if s.save() != nil {
			s.state.Replay = previous
			return "", ErrPending
		}
	}
	return out.State, nil
}

// Each write is bracketed by a sealed intent and a new physical receipt.
// If the write won but saving its receipt did not, admit only the precise
// planned change. Partial writes and unrelated changes remain pending.
func (s *session) advanceInstall(ctx context.Context, v *bundle.Verified) error {
	st := &s.state
	i := st.Install
	if (i.Name == "") != (i.Email == "") {
		return ErrPending
	}
	if i.Step == verifyReader {
		if st.Checkout != "" || st.Marker != "" ||
			checkout.VerifyInstalled(ctx, st.Root, st.Branch, v.Range(), i.Before.Receipt) != nil {
			return ErrPending
		}
	} else if st.Checkout == "" || st.Checkout != identity(st.Root) {
		return ErrPending
	}
	inspect := func() (checkout.Enrollment, error) {
		return checkout.InspectEnrollment(ctx, st.Root, i.Before.Receipt)
	}
	now, err := inspect()
	if err != nil {
		return ErrPending
	}
	switch i.Step {
	case verifyReader:
		if now.Receipt != i.Before.Receipt || now.Guard || now.Marked {
			return ErrPending
		}
		st.Checkout = identity(st.Root)
		if st.Checkout == "" {
			return ErrPending
		}
		if i.Name != "" {
			i.WriterConfig, err = pullflow.EncryptedWriterDigest(ctx, st.Root, i.Name, i.Email)
			if err != nil {
				return ErrPending
			}
			i.Step = prepareWriter
		} else {
			i.Step = markCheckout
		}
	case prepareWriter:
		if i.Name == "" || i.Before.Guard || i.Before.Marked || st.Marker != "" {
			return ErrPending
		}
		if now == i.Before {
			if pullflow.PrepareEncryptedWriter(ctx, st.Root, i.Name, i.Email) != nil {
				return ErrPending
			}
			now, err = inspect()
		}
		// Activation always renames a fresh config over the reader config.
		// An in-place edit cannot be the result of that operation.
		if err != nil || now.Fixed != i.Before.Fixed || !now.Guard || now.Marked ||
			now.Config != i.WriterConfig || now.ConfigID == i.Before.ConfigID {
			return ErrPending
		}
		i.Step = markCheckout
	case markCheckout:
		if i.Before.Marked || i.Before.Guard != (i.Name != "") || !identifier(st.Marker, 64) {
			return ErrPending
		}
		if now == i.Before {
			if plainblock.Mark(ctx, st.Root, st.Marker) != nil {
				return ErrPending
			}
			now, err = inspect()
		}
		if err != nil || !now.Marked || now.Fixed != i.Before.Fixed || now.Writer != i.Before.Writer || !s.bound(ctx) {
			return ErrPending
		}
		i.Step = confirmCheckout
	case confirmCheckout:
		if now != i.Before || !now.Marked || now.Guard != (i.Name != "") || !s.bound(ctx) {
			return ErrPending
		}
		st.Install = nil
		if err := s.save(); err != nil {
			st.Install = i
			return err
		}
		return nil
	default:
		return ErrPending
	}
	if i.Step == markCheckout {
		var random [32]byte
		rand.Read(random[:])
		st.Marker = hex.EncodeToString(random[:])
	}
	i.Before = now
	return s.save()
}
