package outergit

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/gitraw"
)

// Both packs reach the receiver before either conditional update. Choose
// the order at the last possible moment, leaving Git to enforce the lease.
// Exclusivity here is relative to this one CAS-respecting view.
func raceChildren(t *testing.T, c Client, r *receiver, parent string, win, lose Envelope) (Evidence, Evidence) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	winner, err := CommitID(c.Format, parent, win)
	if err != nil {
		t.Fatal(err)
	}
	secondArrived, firstCommitted := make(chan struct{}), make(chan struct{})
	r.afterPack = func(u Update) error {
		wait := secondArrived
		if u.Tip != winner {
			close(secondArrived)
			wait = firstCommitted
		}
		select {
		case <-wait:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	r.afterUpdate = func(u Update) error {
		if u.Tip == winner {
			close(firstCommitted)
		}
		return nil
	}
	defer func() { r.afterPack, r.afterUpdate = nil, nil }()
	start := len(r.packs)
	type result struct {
		Evidence
		err error
	}
	done := make(chan result, 1)
	go func() {
		e, err := c.Advance(ctx, parent, allow, win)
		done <- result{e, err}
	}()
	var prepared Update
	loser, err := c.Advance(ctx, parent, func(_ context.Context, u Update) error {
		prepared = u
		return nil
	}, lose)
	w := <-done
	if w.err != nil || w.Tip != winner || !w.ExactReadback || len(r.packs) != start+2 {
		t.Fatalf("expected one winner and exactly two transfers: %v", w.err)
	}
	requireFailure(t, loser, err, ErrUncertain)
	if !loser.Local.Closed || !loser.Local.CASAttempted || loser.Update != prepared {
		t.Fatal("lost evidence for rejected transfer")
	}
	if got, err := c.Observe(ctx, parent); err != nil || got != winner {
		t.Fatalf("conditional update: %v", err)
	}
	if _, err := c.Observe(ctx, loser.Tip); !errors.Is(err, ErrChanged) {
		t.Fatal("sibling accepted as ancestor")
	}
	for i := start; i < start+2; i++ {
		s := r.inventory(t, i)
		if containsMarker(s, privateMarkers...) {
			t.Fatal("private marker in concurrent pack")
		}
		if _, ok := s[loser.Tip]; ok {
			switch lose.Kind {
			case Authorize:
				if len(s) != 4 || containsMarker(s, "ring-", "directory-", "package-") {
					t.Fatal("rejected A leaked material")
				}
			case Policy:
				if len(s) != 6 || !containsMarker(s, "ring-two") {
					t.Fatal("missing possible disclosure")
				}
			}
		}
	}
	return w.Evidence, loser
}

func TestConcurrentChildrenAndAdministrativeRaces(t *testing.T) {
	c, r := fixture(t, gitraw.SHA1)
	base := genesis(t, c)
	w, _ := raceChildren(t, c, r, base.Tip, data(base.Tip, "two"), data(base.Tip, "other"))
	d, _ := raceChildren(t, c, r, w.Tip, data(w.Tip, "three"), signed(Authorize, w.Tip, controls("two")))
	a, err := c.Advance(t.Context(), d.Tip, allow, signed(Authorize, d.Tip, controls("two")))
	if err != nil {
		t.Fatal(err)
	}
	replacement, p := raceChildren(t, c, r, a.Tip, signed(Authorize, a.Tip, controls("rotated")), signed(Policy, a.Tip, controls("two")))
	if p.Dispatch != TransferPossible || p.ExactReadback {
		t.Fatal("rejected P cannot clear possible exposure")
	}
	e, err := c.Advance(t.Context(), replacement.Tip, allow, data(replacement.Tip, "blocked"))
	requireFailure(t, e, err, ErrInvalid)
	// Rotation is a wire/controller decision. A substituted or abandoned
	// target and a verifier refusal both stop before transport.
	e, err = c.Advance(t.Context(), replacement.Tip, allow, signed(Policy, replacement.Tip, controls("two")))
	requireFailure(t, e, err, ErrUnverified)
	verify := c.Verify
	c.Verify = func(ctx context.Context, b Binding, line []Entry) error {
		if line[len(line)-1].Kind == Policy {
			return errPrivate
		}
		return verify(ctx, b, line)
	}
	e, err = c.Advance(t.Context(), replacement.Tip, allow, signed(Policy, replacement.Tip, controls("rotated")))
	requireFailure(t, e, err, ErrUnverified)
	if got, err := c.Observe(t.Context(), a.Tip); err != nil || got != replacement.Tip {
		t.Fatalf("pending line changed: %v", err)
	}
}

func TestCreationUsesAbsenceAtCAS(t *testing.T) {
	c, r := fixture(t, gitraw.SHA1)
	ctx := t.Context()
	var winner Evidence
	// Occupy the previously empty destination between preflight and CAS.
	e, err := c.Create(ctx, signed(Authorize, "", controls("loser")), func(context.Context, Update) error {
		winner = create(t, c)
		return nil
	})
	requireFailure(t, e, err, ErrUncertain)
	if !e.Local.CASAttempted || len(r.packs) != 2 || len(r.inventory(t, 1)) != 4 {
		t.Fatal("late competing creation was not checked against absence")
	}
	if tip, err := c.Observe(ctx, winner.Tip); err != nil || tip != winner.Tip {
		t.Fatalf("creation overwrote competing A1: %v", err)
	}
}
