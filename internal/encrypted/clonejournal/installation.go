//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package clonejournal

import (
	"context"
	"crypto/sha256"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/encrypted/evidence"
)

// Installation binds a single pending or completed checkout to its exact
// audited observation. The protected Pin identifies the path and branch.
type Installation struct {
	Attempt                string
	Head                   evidence.Checkpoint
	StartedAt, CompletedAt int64
	Stage                  InstallStage `json:",omitzero"`
	AuthorizedAt           int64        `json:",omitzero"`
}

// InstallStage is private evidence of a single, fully audited sibling.
// Head supplies the inner format and tip. An empty Base denotes a full range.
// Expires bounds the host approval independently of the policy.
type InstallStage struct {
	Operation, Base, Digest string
	Length, Expires         int64
	ReceiptName             string
	ReceiptDigest           [32]byte
}

func (s InstallStage) valid(head evidence.Checkpoint) bool {
	name, ok := strings.CutPrefix(s.ReceiptName, ".engram-e4-")
	return ok && len(name) == 26 && strings.Trim(name, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") == "" &&
		s.ReceiptDigest != ([32]byte{}) && id(s.Operation, 32) && hashes(s.Digest) &&
		s.Length > 0 && s.Length <= 1<<30 && s.Expires > 0 &&
		(s.Base == "" || oid(head.Inner, s.Base) && s.Base != head.Tip)
}

func (i Installation) pending() bool { return i.Attempt != "" && i.CompletedAt == 0 }

func (s State) installable() error {
	if s.Receiving || s.RefreshRequired || s.Conflict.Kind != "" || len(s.Holds) != 0 || s.Observed.At == 0 {
		return ErrBlocked
	}
	if s.TimeFloor >= s.Observed.PolicyExpires || s.Installation.pending() && s.Installation.Stage.Expires != 0 && s.TimeFloor >= s.Installation.Stage.Expires {
		return ErrTime
	}
	return nil
}

// StageInstall serializes preparation, protected receipt, host recheck and
// the single delivery to move. A partially recorded stage is never resumed.
// Callbacks are synchronous, private, cancellation-aware host boundaries.
// An error from move can mean that the checkout is already visible.
func (j Journal) StageInstall(ctx context.Context, generation uint64, attempt string, expires int64,
	prepare func(context.Context) (InstallStage, error), recheck func(context.Context) error,
	move func(context.Context, Observation, Installation) error) (State, error) {
	if prepare == nil || recheck == nil || move == nil {
		return State{}, ErrCapability
	}
	return j.change(ctx, generation, func(t *transaction) error {
		s := &t.state
		i := &s.Installation
		if !i.pending() || attempt != i.Attempt || i.Head != s.Observed.Head ||
			i.Stage != (InstallStage{}) || i.AuthorizedAt != 0 || j.Pin.Creation {
			return ErrBlocked
		}
		until := min(expires, s.Observed.PolicyExpires)
		var stage InstallStage
		err := t.installStep(until, func(ctx context.Context) error {
			var err error
			stage, err = prepare(ctx)
			return err
		})
		if err != nil {
			return err
		}
		if !stage.valid(i.Head) || stage.Expires != expires {
			return ErrInvalid
		}
		i.Stage = stage
		if err := t.commit(); err != nil {
			return err
		}
		if err := t.installStep(until, recheck); err != nil {
			return err
		}
		// A crash in recheck cannot turn an abandoned sibling into a
		// reconcilable installation. Persist authorization separately.
		i.AuthorizedAt = s.TimeFloor
		if err := t.commit(); err != nil {
			return err
		}
		return t.installStep(until, func(ctx context.Context) error {
			return move(ctx, s.Observed, *i)
		})
	})
}

// Resample protected time at every boundary, including after failed checks.
// Now has whole-second resolution and may run on a synthetic epoch. Reserve
// the fractional second and cap the monotonic deadline before every callback.
func (t *transaction) installStep(until int64, step func(context.Context) error) error {
	start := time.Now()
	if err := t.advanceClock(); err != nil {
		return err
	}
	if err := t.state.installable(); err != nil {
		return err
	}
	if until <= t.state.TimeFloor || until-t.state.TimeFloor <= 1 {
		return ErrTime
	}
	deadline := start.Add(time.Duration(min(120, until-t.state.TimeFloor-1)) * time.Second)
	ctx, cancel := context.WithDeadline(t.ctx, deadline)
	defer cancel()
	if err := t.checkInstallImage(ctx); err != nil {
		return err
	}
	result := step(ctx)
	if err := t.advanceClock(); err != nil {
		return err
	}
	if t.state.TimeFloor >= until {
		return ErrTime
	}
	if result != nil {
		return ErrInvalid
	}
	return ctx.Err()
}

// Reopen the directory listing, local bytes and external seal under the
// original lock. Do not repair or adopt any newly introduced stage here.
func (t *transaction) checkInstallImage(ctx context.Context) error {
	if seal, err := t.Anchor.Load(ctx); err != nil || seal != t.seal {
		return ErrState
	}
	if err := t.checkDir(); err != nil {
		return err
	}
	dir, err := t.root.Open(".")
	if err != nil {
		return ErrStorage
	}
	defer dir.Close()
	names, err := dir.Readdirnames(2)
	if err != nil || len(names) != 1 || names[0] != current {
		return ErrStorage
	}
	raw, err := t.readFile(current)
	if err != nil || sha256.Sum256(raw) != t.seal.Digest {
		return ErrState
	}
	return ctx.Err()
}

// BeginInstall must succeed before the caller starts checkout installation.
func (j Journal) BeginInstall(ctx context.Context, generation uint64, attempt string) (State, error) {
	return j.change(ctx, generation, func(t *transaction) error {
		s := &t.state
		if !id(attempt, 32) {
			return ErrInvalid
		}
		if j.Pin.Creation || s.Installation.Attempt != "" {
			return ErrBlocked
		}
		if err := s.installable(); err != nil {
			return err
		}
		s.Installation = Installation{Attempt: attempt, Head: s.Observed.Head, StartedAt: s.TimeFloor}
		return t.commit()
	})
}

// Both the recorded receipt and successful recheck must precede recovery.
// Inspecting a matching checkout cannot authorize a move retroactively.
func (i Installation) authorized(o Observation, floor int64) bool {
	return i.pending() && i.Head == o.Head && i.Stage.valid(i.Head) &&
		o.At > 0 && i.StartedAt >= o.At && i.AuthorizedAt >= i.StartedAt &&
		i.AuthorizedAt <= floor && i.AuthorizedAt < min(i.Stage.Expires, o.PolicyExpires)
}

// CompleteInstall also reconciles an interrupted installation. inspect must
// independently validate the actual installed checkout, recovery identity,
// branch, accepted head, index and working draft for this attempt. A failed
// inspection leaves the intent pending. Never automatically repeat a rename.
func (j Journal) CompleteInstall(ctx context.Context, generation uint64, inspect func(context.Context, Pin, Installation) (evidence.Checkpoint, error)) (State, error) {
	if inspect == nil {
		return State{}, ErrCapability
	}
	return j.change(ctx, generation, func(t *transaction) error {
		s := &t.state
		if j.Pin.Creation || !s.Installation.authorized(s.Observed, s.TimeFloor) {
			return ErrBlocked
		}
		if err := s.installable(); err != nil {
			return err
		}
		actual, err := inspect(t.ctx, j.Pin, s.Installation)
		if clockErr := t.advanceClock(); clockErr != nil {
			return clockErr
		}
		if err != nil || actual != s.Installation.Head || actual != s.Observed.Head {
			return ErrInvalid
		}
		if err = s.installable(); err != nil {
			return err
		}
		s.Installation.CompletedAt = s.TimeFloor
		return t.commit()
	})
}

// RecheckIntegration protects the clock for an existing invited checkout.
// The caller owns the operation lock and checks local permission, identity,
// guards and the exact operation independently. A clock sample or an older
// installation by itself never proves the latest integration.
func (j Journal) RecheckIntegration(ctx context.Context, g uint64, want Observation, expires int64) (State, error) {
	return j.change(ctx, g, func(t *transaction) error {
		s := &t.state
		if j.Pin.Creation || s.Installation.CompletedAt == 0 || s.Observed != want || s.Pending != (PendingAudit{}) {
			return ErrBlocked
		}
		if err := s.installable(); err != nil {
			return err
		}
		return t.protectedTime(min(expires, s.Observed.PolicyExpires))
	})
}
