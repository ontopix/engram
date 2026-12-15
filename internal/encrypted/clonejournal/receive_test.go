//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package clonejournal

import (
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// One unverified D before A2/P2 forces both preventive holds. The scan
// pairs each wire result with the links from the same raw outer walk.
func update(floor evidence.Checkpoint) (wire.Restriction, wire.Restriction, []Link, Audit) {
	a := wire.Restriction{Kind: wire.Authorize, OID: outer("A2"), ID: hash("A2"), PolicyID: floor.Policy,
		Sequence: 5, Revision: 1, Epoch: 1, Target: hash("target2"), Deadline: 190, PreventiveOnly: true}
	p := wire.Restriction{Kind: wire.Policy, OID: outer("P2"), ID: hash("P2"), PolicyID: hash("P2"),
		Sequence: 6, Revision: 2, Epoch: 2, PreventiveOnly: true}
	path := []Link{
		{wire.Data, outer("D2"), hash("D2"), floor.Commit, floor.Record},
		{wire.Authorize, a.OID, a.ID, outer("D2"), hash("D2")},
		{wire.Policy, p.OID, p.ID, a.OID, a.ID},
	}
	audit := audited(floor)
	audit.Head = evidence.Checkpoint{Binding: floor.Binding, Sequence: 6, Commit: p.OID, Record: p.ID,
		Policy: p.ID, Revision: 2, Epoch: 2, Tip: hash("D2 inner")}
	return a, p, path, audit
}

func TestRestrictionsSurviveInvalidIntermediateAndRestart(t *testing.T) {
	ctx := t.Context()
	j := fixture(t, false)
	before := observed(t, j)
	a, p, path, verified := update(before.Observed.Head)
	var late Keep
	_, err := j.Receive(ctx, before.Generation, func(ctx context.Context, _ wire.RestrictiveFloor, k Keep) (Audit, error) {
		late = k
		for i, hold := range []wire.Restriction{a, p} {
			part := path[:2]
			if i == 1 {
				part = path[2:]
			}
			must(t, k(hold, part))
			// Check the durable image and external seal before returning to
			// the consumer, while the receive lock is still held.
			raw, err := os.ReadFile(filepath.Join(j.Dir, current))
			must(t, err)
			anchor, err := j.Anchor.Load(ctx)
			must(t, err)
			if anchor.Digest != sha256.Sum256(raw) || anchor.Generation != before.Generation+uint64(i)+2 {
				t.Fatal("hold was deferred")
			}
		}
		return verified, privateFailure
	})
	want(t, err, ErrInvalid)
	want(t, late(a, path[:2]), ErrBlocked)
	s := read(t, j)
	if !slices.Equal(s.Holds, []wire.Restriction{a, p}) || s.Observed != before.Observed || !s.RefreshRequired {
		t.Fatal("lost restrictions or promoted unchecked result")
	}
	_, err = j.BeginInstall(ctx, s.Generation, short("stale"))
	want(t, err, ErrBlocked)
	// A valid old checkpoint and a truncated rescan cannot clear a hold.
	for _, n := range []int{0, 1} {
		_, err = j.Receive(ctx, s.Generation, func(_ context.Context, _ wire.RestrictiveFloor, k Keep) (Audit, error) {
			if n == 1 {
				must(t, k(a, path[:2]))
			}
			return audited(before.Observed.Head), nil
		})
		want(t, err, ErrLine)
		s = read(t, j)
		if len(s.Holds) != 2 || s.Observed != before.Observed {
			t.Fatal("regression")
		}
	}
	// The exact retained prefix plus all audits can advance the checkpoint.
	s, err = j.Receive(ctx, s.Generation, func(_ context.Context, _ wire.RestrictiveFloor, k Keep) (Audit, error) {
		must(t, k(a, path[:2]))
		must(t, k(p, path[2:]))
		return verified, nil
	})
	must(t, err)
	if s.Observed.Head != verified.Head || s.Installation.Attempt != "" || len(s.Holds) != 0 {
		t.Fatal("missing separate observation")
	}
}

func TestDivergentAdministrativeViewFreezes(t *testing.T) {
	j := fixture(t, false)
	s := observed(t, j)
	a, _, path, _ := update(s.Observed.Head)
	for i := range 2 {
		_, err := j.Receive(t.Context(), s.Generation, func(_ context.Context, _ wire.RestrictiveFloor, k Keep) (Audit, error) {
			return Audit{}, k(a, path[:2])
		})
		want(t, err, ErrLine)
		s = read(t, j)
		if i == 0 {
			a.ID, a.OID = hash("fork"), outer("fork")
			path[1].Record, path[1].Commit = a.ID, a.OID
		}
	}
	if len(s.Holds) != 1 || s.Holds[0].ID == a.ID || s.Conflict != a {
		t.Fatal("conflicting view not retained")
	}
	_, err := j.Receive(t.Context(), s.Generation, func(context.Context, wire.RestrictiveFloor, Keep) (Audit, error) {
		t.Fatal("attempted automated conflict resolution")
		return Audit{}, nil
	})
	want(t, err, ErrBlocked)
}

func TestAuditMustProveEveryLinkAndExactFloor(t *testing.T) {
	j := fixture(t, false)
	before := observed(t, j)
	base := before.Observed.Head
	extend := func() Audit {
		a := audited(base)
		a.Head.Sequence++
		a.Head.Commit, a.Head.Record, a.Head.Tip = outer("D2"), hash("D2"), hash("D2 inner")
		a.Tail = []Link{{wire.Data, a.Head.Commit, a.Head.Record, base.Commit, base.Record}}
		return a
	}
	for _, tc := range []struct {
		name   string
		mutate func(*Audit)
		target error
	}{
		{"missing path", func(a *Audit) { a.Tail = nil }, ErrLine},
		{"wrong parent", func(a *Audit) { a.Tail[0].Parent = outer("fork") }, ErrLine},
		{"wrong previous", func(a *Audit) { a.Tail[0].Previous = hash("fork") }, ErrLine},
		{"skipped hold", func(a *Audit) { a.Tail[0].Kind = wire.Policy }, ErrLine},
		{"equal height fork", func(a *Audit) { a.Tail = nil; a.Head.Sequence-- }, ErrLine},
		{"changed inner at floor", func(a *Audit) { a.Floor.Tip = hash("other") }, ErrLine},
		{"missing floor", func(a *Audit) { a.Floor = evidence.Checkpoint{} }, ErrLine},
		{"wrong destination", func(a *Audit) { a.Head.Destination = hash("other") }, ErrLine},
		{"new policy without hold", func(a *Audit) { a.Head.Policy = hash("other") }, ErrLine},
		{"expired", func(a *Audit) { a.PolicyExpires = 100 }, ErrTime},
		{"changed expiry", func(a *Audit) { a.PolicyExpires++ }, ErrInvalid},
		{"missing audit", func(a *Audit) { a.Digest = "" }, ErrLine},
		{"budget", func(a *Audit) { a.Head.Sequence = maxLinks + 1 }, ErrLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := extend()
			tc.mutate(&a)
			_, err := j.Receive(t.Context(), read(t, j).Generation, func(context.Context, wire.RestrictiveFloor, Keep) (Audit, error) {
				return a, nil
			})
			want(t, err, tc.target)
			if after := read(t, j); after.Observed != before.Observed || !after.RefreshRequired {
				t.Fatal("audit changed checkpoint")
			}
		})
	}
	s, err := j.Receive(t.Context(), read(t, j).Generation, func(context.Context, wire.RestrictiveFloor, Keep) (Audit, error) { return extend(), nil })
	must(t, err)
	_, err = j.Receive(t.Context(), s.Generation, func(context.Context, wire.RestrictiveFloor, Keep) (Audit, error) {
		a := audited(base)
		a.Floor = s.Observed.Head
		return a, nil
	})
	want(t, err, ErrLine)
	if read(t, j).Observed != s.Observed {
		t.Fatal("rolled back verified extension")
	}
}

func TestPendingAndDenialAreNeverAudited(t *testing.T) {
	j := fixture(t, false)
	before := observed(t, j)
	a, p, _, _ := update(before.Observed.Head)
	a.Sequence, a.PreventiveOnly, a.Deadline = 4, false, 0
	p.Sequence, p.PreventiveOnly = 5, false
	links := []Link{{wire.Authorize, a.OID, a.ID, j.Pin.Minimum.Commit, j.Pin.Minimum.Record}, {wire.Policy, p.OID, p.ID, a.OID, a.ID}}
	for n := 1; n <= 2; n++ {
		_, err := j.Receive(t.Context(), read(t, j).Generation, func(_ context.Context, _ wire.RestrictiveFloor, k Keep) (Audit, error) {
			must(t, k(a, links[:1]))
			if n == 2 {
				must(t, k(p, links[1:]))
			}
			return Audit{}, privateFailure
		})
		want(t, err, ErrInvalid)
		s := read(t, j)
		if len(s.Holds) != n || s.Holds[0] != a || s.Observed != before.Observed {
			t.Fatal("lost denial or pending A")
		}
		_, err = j.BeginInstall(t.Context(), s.Generation, short("install"))
		want(t, err, ErrBlocked)
	}
}

func TestUnprovenHoldCannotBeSkipped(t *testing.T) {
	for _, test := range []string{"missing predecessor", "preventive downgraded", "link budget"} {
		t.Run(test, func(t *testing.T) {
			j := fixture(t, false)
			before := observed(t, j)
			a, _, path, _ := update(before.Observed.Head)
			target := ErrLine
			switch test {
			case "missing predecessor":
				path[1].Previous = hash("fork")
			case "preventive downgraded":
				a.PreventiveOnly = false
			case "link budget":
				a.Sequence = maxLinks + 1
				target = ErrLimit
			}
			_, err := j.Receive(t.Context(), before.Generation, func(_ context.Context, _ wire.RestrictiveFloor, k Keep) (Audit, error) {
				_ = k(a, path[:2])
				return audited(j.Pin.Minimum), nil
			})
			want(t, err, target)
			s := read(t, j)
			if !s.Receiving || s.Observed != before.Observed {
				t.Fatal("unaccounted hold allowed progress")
			}
			_, err = j.BeginInstall(t.Context(), s.Generation, short("stale"))
			want(t, err, ErrBlocked)
		})
	}
}

func TestAdministrativeOnlyExtensionPreservesInnerTip(t *testing.T) {
	j := fixture(t, false)
	s := observed(t, j)
	a, p, _, audit := update(s.Observed.Head)
	a.Sequence, a.PreventiveOnly = 4, false
	p.Sequence, p.PreventiveOnly = 5, false
	audit.Head.Sequence = 5
	scan := func(_ context.Context, _ wire.RestrictiveFloor, k Keep) (Audit, error) {
		must(t, k(a, []Link{{wire.Authorize, a.OID, a.ID, j.Pin.Minimum.Commit, j.Pin.Minimum.Record}}))
		must(t, k(p, []Link{{wire.Policy, p.OID, p.ID, a.OID, a.ID}}))
		return audit, nil
	}
	_, err := j.Receive(t.Context(), s.Generation, scan)
	want(t, err, ErrLine)
	s = read(t, j)
	if len(s.Holds) != 2 || s.Observed.Head != j.Pin.Minimum {
		t.Fatal("new inner tip without data")
	}
	audit.Head.Tip = j.Pin.Minimum.Tip
	s, err = j.Receive(t.Context(), s.Generation, scan)
	must(t, err)
	if s.Observed.Head != audit.Head || s.Installation.Attempt != "" {
		t.Fatal("missing policy-only advancement")
	}
}
