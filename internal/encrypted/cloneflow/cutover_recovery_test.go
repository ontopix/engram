//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"errors"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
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
	if err != nil || r.reader == nil || pin != s.Permit.Pin || intent != s.Flight.Intent ||
		s.Seed.Physical != r.reader.identity || pin.Binding != r.reader.binding {
		return ErrTrust
	}
	return r.authorized(ctx, s, r.reader.age)
}

func (r cutoverRecovery) authorized(ctx context.Context, s cutoverState, age *ageprovider.Provider) error {
	pin, intent := s.Permit.Pin, s.Flight.Intent
	if s.Phase != cutoverExposed || age == nil || r.slot == nil || s.Permit.Journal != hash([]byte(r.disk)) ||
		r.log.Pin.Binding != pin.Binding || r.log.Pin.Checkout != pin.Checkout || r.log.Pin.Branch != pin.Branch ||
		r.log.Pin.Grant != r.member.Grant || r.member.Grant != (evidence.Grant{Recipient: intent.Authority.Member, Access: "writer"}) {
		return ErrTrust
	}
	recipient, err := age.Recipient(ctx, r.member.Identity)
	if err != nil || hash([]byte(recipient)) != intent.Authority.Member {
		return ErrTrust
	}
	return ctx.Err()
}

// Recovery may start from the seed or from D2 after the first inspection.
// Both cases require a fresh audit before an inclusion receipt is accepted.
func (r cutoverRecovery) checkpoint(ctx context.Context, s cutoverState) (clonejournal.State, error) {
	a, err := r.log.Read(ctx)
	if err != nil || a.Installation.CompletedAt == 0 || a.Installation.Head != s.Seed.Head ||
		a.RefreshRequired || a.Receiving || a.Conflict.Kind != "" || len(a.Holds) != 0 ||
		a.Pending != (clonejournal.PendingAudit{}) || a.Observed.At == 0 ||
		a.Observed.Head != s.Flight.Child.Head && (a.Observed.Head != s.Seed.Head || a.Observed.Digest != s.Seed.Audit) {
		return clonejournal.State{}, ErrTrust
	}
	return a, nil
}

// Validate the local evidence without opening a service. After a confirmed
// E6 receipt, only the operator's final local transition may be missing.
func (r cutoverRecovery) local(ctx context.Context, s cutoverState, cfg Config) (datajournal.Attempt, error) {
	var zero datajournal.Attempt
	if s.Seed.Head.Binding != cfg.Binding || s.Seed.Physical != cfg.Identity {
		return zero, ErrTrust
	}
	age, err := ageprovider.Open(ctx, cfg.AgeDir)
	if err != nil || r.authorized(ctx, s, age) != nil {
		return zero, ErrTrust
	}
	before, err := r.checkpoint(ctx, s)
	if err != nil {
		return zero, ErrTrust
	}
	log, err := r.journal(s.Permit.Pin)
	if err != nil {
		return zero, ErrTrust
	}
	state, err := log.Read(ctx)
	if err != nil || len(state.Attempts) != 1 {
		return zero, ErrTrust
	}
	last := state.Last()
	if last != s.Flight && (!s.included(last) || before.Observed.Head != last.Receipt.Head) {
		return zero, ErrTrust
	}
	at, err := r.Now(ctx)
	if err != nil || at < max(state.TimeFloor, before.TimeFloor) || at >= s.Seed.PolicyExpires {
		return zero, ErrTrust
	}
	return last, nil
}

// Open advertises immediately. Only an authenticated unresolved attempt
// may reach that first service inspection.
func (r cutoverRecovery) connect(ctx context.Context, cfg Config, open func(context.Context, Config) (*Reader, error)) (*Reader, error) {
	s, err := r.operator.read(ctx)
	if err != nil || open == nil || r.reader != nil {
		return nil, ErrTrust
	}
	last, err := r.local(ctx, s, cfg)
	if err != nil || last != s.Flight {
		return nil, ErrTrust
	}
	return open(ctx, cfg)
}

func (r cutoverRecovery) open(ctx context.Context, s cutoverState) (datajournal.Journal, error) {
	if err := r.CheckObservation(ctx, s.Permit.Pin, s.Flight.Intent); err != nil {
		return datajournal.Journal{}, err
	}
	return r.journal(s.Permit.Pin)
}

func (r cutoverRecovery) journal(pin datajournal.Pin) (datajournal.Journal, error) {
	store, anchor, err := journalstore.Data(r.disk, r.slot)
	return datajournal.Journal{Host: r, Pin: pin, Store: store, Anchor: anchor}, err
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
func (r cutoverRecovery) confirm(ctx context.Context, cfg Config, proposed datajournal.Receipt) error {
	s, err := r.operator.read(ctx)
	if err != nil || s.Phase != cutoverExposed {
		return ErrTrust
	}
	last, err := r.local(ctx, s, cfg)
	if err != nil || !s.included(last) || last.Receipt != proposed {
		return ErrTrust
	}
	next := s
	next.Phase, next.Pilot = cutoverChecking, proposed
	return r.operator.advance(ctx, s, next)
}

func (r cutoverRecovery) reconcile(t *testing.T, s cutoverState, cfg Config) datajournal.Attempt {
	t.Helper()
	ctx := t.Context()
	log, err := r.open(ctx, s)
	must(t, err)
	state, err := log.Read(ctx)
	must(t, err)
	if len(state.Attempts) != 1 || state.Last() != s.Flight || r.confirm(ctx, cfg, datajournal.Receipt{}) == nil {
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
		before, err := r.checkpoint(ctx, s)
		if err != nil {
			return datajournal.Receipt{}, ErrTrust
		}
		seen := before.Observed.Head == s.Flight.Child.Head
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
	r.reader = nil
	cfg.Scratch = private(t)
	r.reader, err = r.connect(ctx, cfg, Open)
	must(t, err)
	log, err = r.open(ctx, s)
	must(t, err)
	state, err = log.Read(ctx)
	must(t, err)
	acquired, err := r.log.Read(ctx)
	must(t, err)
	if acquired.Observed.Head != s.Flight.Child.Head || state.Last() != s.Flight {
		t.Fatal("expected an authenticated D2 and the original uncertain dispatch")
	}
	if r.confirm(ctx, cfg, datajournal.Receipt{}) == nil {
		t.Fatal("the acquisition checkpoint alone confirmed the pilot")
	}
	_, err = log.Reconcile(ctx, state.Generation, s.Flight.Attempt, inspect)
	must(t, err)
	checked, err := r.log.Read(ctx)
	must(t, err)
	if checked.Generation <= acquired.Generation || checked.Observed.Head != acquired.Observed.Head ||
		checked.Observed.Digest != acquired.Observed.Digest {
		t.Fatal("recovery skipped a fresh audit of the exact pilot")
	}
	// Lose the in-process result after E6 confirmation. Complete the local
	// operator record from the sealed receipt without reopening the service.
	r.reader = nil
	if _, err := r.connect(ctx, cfg, func(context.Context, Config) (*Reader, error) {
		t.Fatal("confirmed attempt opened the service a second time")
		return nil, ErrTrust
	}); err != ErrTrust {
		t.Fatal("confirmed attempt still admitted a recovery observation")
	}
	x, err := r.local(ctx, s, cfg)
	must(t, err)
	bad := x.Receipt
	bad.Audit = hash([]byte(nonce()))
	if !s.included(x) || r.confirm(ctx, cfg, bad) == nil {
		t.Fatal("missing inclusion or substituted pilot receipt")
	}
	must(t, r.confirm(ctx, cfg, x.Receipt))
	return x
}
