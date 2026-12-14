//go:build darwin && arm64

package clonejournal

import (
	"context"

	"github.com/ontopix/engram/internal/encrypted/evidence"
)

// Installation binds a single pending or completed checkout to its exact
// audited observation. The protected Pin identifies the path and branch.
type Installation struct {
	Attempt                string
	Head                   evidence.Checkpoint
	StartedAt, CompletedAt int64
}

func (i Installation) pending() bool { return i.Attempt != "" && i.CompletedAt == 0 }

func (s State) installable() error {
	if s.RefreshRequired || len(s.Holds) != 0 || s.Observed.At == 0 {
		return ErrBlocked
	}
	if s.TimeFloor >= s.Observed.PolicyExpires {
		return ErrTime
	}
	return nil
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
		if !s.Installation.pending() {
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
