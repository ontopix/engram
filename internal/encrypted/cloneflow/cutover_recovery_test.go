//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"errors"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/journalstore"
	"github.com/ontopix/engram/internal/encrypted/outergit"
)

// The replacement controller gets a new reader and the acquisition and
// publication journals. It has no signer, grant launcher or delivery handle.
type cutoverRecovery struct {
	operator cutoverAuthority
	reader   *Reader
	log      clonejournal.Journal
	member   Material
	disk     string
	slot     *witness
}

func (r cutoverRecovery) Now(ctx context.Context) (int64, error) { return now(ctx) }
func (cutoverRecovery) CheckDecision(context.Context, datajournal.Pin, datajournal.Request) error {
	return ErrTrust
}
func (cutoverRecovery) CheckReplay(context.Context, datajournal.Pin, datajournal.Replay) error {
	return ErrTrust
}
func (r cutoverRecovery) CheckObservation(ctx context.Context, pin datajournal.Pin, intent datajournal.Intent) error {
	s, err := r.operator.read(ctx)
	if err != nil || s.Phase != cutoverExposed || pin != s.Permit.Pin || intent != s.Flight.Intent ||
		s.Permit.Journal != hash([]byte(r.disk)) || s.Seed.Physical != r.reader.identity ||
		r.log.Pin.Binding != pin.Binding || r.log.Pin.Checkout != pin.Checkout || r.log.Pin.Branch != pin.Branch ||
		r.log.Pin.Grant != r.member.Grant || r.member.Grant != (evidence.Grant{Recipient: intent.Authority.Member, Access: "writer"}) {
		return ErrTrust
	}
	recipient, err := r.reader.age.Recipient(ctx, r.member.Identity)
	if err != nil || hash([]byte(recipient)) != intent.Authority.Member {
		return ErrTrust
	}
	return ctx.Err()
}

func (r cutoverRecovery) open(ctx context.Context, s cutoverState) (datajournal.Journal, error) {
	if err := r.CheckObservation(ctx, s.Permit.Pin, s.Flight.Intent); err != nil {
		return datajournal.Journal{}, err
	}
	store, anchor, err := journalstore.Data(r.disk, r.slot)
	return datajournal.Journal{Host: r, Pin: s.Permit.Pin, Store: store, Anchor: anchor}, err
}

func (s cutoverState) included(x datajournal.Attempt) bool {
	return x.Phase == datajournal.Confirmed && x.Intent == s.Flight.Intent && x.Dispatch == s.Flight.Dispatch &&
		x.Number == s.Flight.Number && x.PreparedAt == s.Flight.PreparedAt && x.Witness == s.Flight.Child &&
		x.WitnessHead == s.Flight.Child.Head && x.Receipt.Head == s.Flight.Child.Head &&
		x.Receipt.Child == s.Flight.Child && x.Receipt.Parent == s.Seed.Head && x.Receipt.Occurrences == 1 &&
		x.Receipt.Attempt == s.Flight.Attempt && x.Receipt.Operation == s.Flight.Child.Operation
}

// Only the exact receipt reloaded from the original E6 slot may advance
// the operator. A matching remote head, a caller's copy or Unknown cannot.
func (r cutoverRecovery) confirm(ctx context.Context, proposed datajournal.Receipt) error {
	s, err := r.operator.read(ctx)
	if err != nil || s.Phase != cutoverExposed {
		return ErrTrust
	}
	log, err := r.open(ctx, s)
	if err != nil {
		return err
	}
	current, err := log.Read(ctx)
	if err != nil || len(current.Attempts) != 1 || !s.included(current.Last()) || current.Last().Receipt != proposed {
		return ErrTrust
	}
	next := s
	next.Phase, next.Pilot = cutoverChecking, proposed
	return r.operator.advance(ctx, s, next)
}

func (r cutoverRecovery) reconcile(t *testing.T, s cutoverState) datajournal.Attempt {
	t.Helper()
	ctx := t.Context()
	log, err := r.open(ctx, s)
	must(t, err)
	state, err := log.Read(ctx)
	must(t, err)
	if len(state.Attempts) != 1 || state.Last() != s.Flight || r.confirm(ctx, datajournal.Receipt{}) == nil {
		t.Fatal("lost original unresolved attempt or adopted missing receipt")
	}
	// Neither another request nor a second handoff can enter its callback.
	other := s.Decision
	other.Attempt, other.Authority.Grant = nonce(), hash([]byte(nonce()))
	_, err = log.Prepare(ctx, state.Generation, other, func(context.Context, datajournal.Pin, datajournal.Request) (datajournal.Proposal, error) {
		t.Fatal("reopened pilot observed for a new attempt")
		return datajournal.Proposal{}, ErrTrust
	})
	if !errors.Is(err, datajournal.ErrBlocked) {
		t.Fatal("pending exposure permitted new work")
	}
	state, err = log.Read(ctx)
	must(t, err)
	u := outergit.Update{Binding: r.reader.dst, Kind: outergit.Data, Expected: s.Seed.Head.Commit, Tip: s.Flight.Child.Head.Commit}
	_, err = log.Dispatch(ctx, state.Generation, s.Flight.Attempt, u, func(context.Context, datajournal.Pin, datajournal.Intent) (datajournal.Proposal, string, datajournal.Comparison, error) {
		t.Fatal("reopened pilot retried its original handoff")
		return datajournal.Proposal{}, "", datajournal.Comparison{}, ErrTrust
	})
	if !errors.Is(err, datajournal.ErrChanged) {
		t.Fatal("original handoff remained dispatchable")
	}
	state, err = log.Read(ctx)
	must(t, err)
	inspect := func(ctx context.Context, p datajournal.Pin, i datajournal.Intent, d datajournal.Dispatch) (datajournal.Receipt, error) {
		if p != s.Permit.Pin || i != s.Flight.Intent || d != s.Flight.Dispatch {
			return datajournal.Receipt{}, ErrTrust
		}
		before, err := r.log.Read(ctx)
		if err != nil || before.Installation.CompletedAt == 0 || before.Installation.Head != s.Seed.Head ||
			before.RefreshRequired || before.Receiving || before.Conflict.Kind != "" || len(before.Holds) != 0 ||
			before.Pending != (clonejournal.PendingAudit{}) {
			return datajournal.Receipt{}, ErrTrust
		}
		// D2 may already be the protected acquisition floor after losing
		// the receipt. Neither that floor nor a later head proves inclusion.
		seen := before.Observed.Head == s.Flight.Child.Head
		if !seen && (before.Observed.Head != s.Seed.Head || before.Observed.Digest != s.Seed.Audit) {
			return datajournal.Receipt{}, ErrTrust
		}
		var trail *auditTrail
		after, got, err := r.reader.receive(ctx, r.log, before.Generation, r.member, nil, &trail)
		if err != nil || !exactObservation(after, got) || got.Checkpoint != s.Flight.Child.Head ||
			seen && got.Digest != before.Observed.Digest {
			return datajournal.Receipt{}, ErrAudit
		}
		return trail.receipt(i, got)
	}

	// Interrupt reconciliation itself. Acquisition has durably observed D2,
	// but the publication journal has not received the inclusion receipt.
	_, err = log.Reconcile(ctx, state.Generation, s.Flight.Attempt,
		func(ctx context.Context, p datajournal.Pin, i datajournal.Intent, d datajournal.Dispatch) (datajournal.Receipt, error) {
			receipt, err := inspect(ctx, p, i, d)
			if err != nil || receipt.Child != s.Flight.Child || receipt.Occurrences != 1 {
				t.Fatal("first inspection did not establish exact inclusion")
			}
			return datajournal.Receipt{}, ErrChanged
		})
	if !errors.Is(err, datajournal.ErrUnknown) {
		t.Fatal("interruption confirmed an unrecorded receipt")
	}
	log, err = r.open(ctx, s)
	must(t, err)
	state, err = log.Read(ctx)
	must(t, err)
	acquired, err := r.log.Read(ctx)
	must(t, err)
	if acquired.Observed.Head != s.Flight.Child.Head || state.Last() != s.Flight {
		t.Fatal("expected an authenticated D2 and the original uncertain dispatch")
	}
	if r.confirm(ctx, datajournal.Receipt{}) == nil {
		t.Fatal("the acquisition checkpoint alone confirmed the pilot")
	}
	reconciled, err := log.Reconcile(ctx, state.Generation, s.Flight.Attempt, inspect)
	must(t, err)
	checked, err := r.log.Read(ctx)
	must(t, err)
	if checked.Generation <= acquired.Generation || checked.Observed.Head != acquired.Observed.Head ||
		checked.Observed.Digest != acquired.Observed.Digest {
		t.Fatal("recovery skipped a fresh audit of the exact pilot")
	}
	x := reconciled.Last()
	bad := x.Receipt
	bad.Audit = hash([]byte(nonce()))
	if !s.included(x) || r.confirm(ctx, bad) == nil {
		t.Fatal("missing inclusion or substituted pilot receipt")
	}
	must(t, r.confirm(ctx, x.Receipt))
	return x
}
