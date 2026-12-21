//go:build darwin && arm64 && !ios

package decisionhold

import (
	"context"
	"fmt"
	"slices"

	"github.com/ontopix/engram/internal/encrypted/datajournal"
)

// Confirm relies exclusively on E6's sealed result of Reconcile, including
// the authenticated walk and any required comparison. Matching tips, a
// successful transfer, a competing child or a closed preparation cannot
// discharge a hold. A later verified suffix is allowed.
func (j Journal) Confirm(ctx context.Context, generation uint64, decision string) (State, error) {
	t, err := j.begin(ctx, generation)
	if err != nil {
		return State{}, err
	}
	h := t.state.Hold
	a := t.data.Last()
	r := a.Receipt
	if !t.state.Active() || decision != h.Decision.ID || h.Request == (datajournal.Request{}) ||
		a.Phase != datajournal.Confirmed || a.Request != h.Request || a.View.Head != h.Decision.Base ||
		r.Parent != a.View.Head || r.Attempt != a.Attempt || r.Operation != a.Child.Operation ||
		r.Child != a.Child || r.Occurrences != 1 || !id(r.Audit, 64) ||
		a.Child.Range.Base != h.Decision.Base.Tip || a.Child.Range.Tip != h.Tip ||
		a.Child.Head.Tip != h.Tip || !live(j.Data.Pin, r.Head) {
		return State{}, ErrBlocked
	}
	return t.close(ctx, "", r.Audit)
}

// Review binds an explicit decision to release the entire old obligation,
// including the uncertain range on interrupted acceptance. Attempt is zero
// only if no E6 intent for the decision was ever committed.
type Review struct {
	Pin                        datajournal.Pin
	Generation, DataGeneration uint64
	Old                        Hold
	Attempt                    datajournal.Attempt
	Accepted                   string
	New                        datajournal.Decision
}

func (Review) Format(f fmt.State, _ rune)   { fmt.Fprint(f, "[private decision review]") }
func (Review) MarshalJSON() ([]byte, error) { return nil, ErrBlocked }

// Approve verifies separately retained evidence of explicit human review,
// fresh authorization, the exact new checkpoint and required freshness,
// reconciliation of ALL previous effects (including uncertain acceptance)
// and permission to release this exact hold. Return the SHA-256 commitment
// to that authenticated record. Never perform a one-shot effect here.
type Approve func(context.Context, Review) (string, error)

// Reconsider consumes a new, release-only decision. It neither publishes
// nor grants permission to do so. The next publication or replay requires
// its own authority. Only E6 reconciliation can settle pending attempts.
func (j Journal) Reconsider(ctx context.Context, generation uint64, next datajournal.Decision, approve Approve) (State, error) {
	if approve == nil {
		return State{}, ErrCapability
	}
	t, err := j.begin(ctx, generation)
	if err != nil {
		return State{}, err
	}
	h := t.state.Hold
	if !t.state.Active() || t.data.Last().Pending() || !validDecision(j.Data.Pin, next) ||
		next.ID == h.Decision.ID || t.spent(next.ID) || next.Base != t.local.Head ||
		h.Decision.Freshness == datajournal.Independent && next.Freshness != datajournal.Independent {
		return State{}, ErrBlocked
	}
	review := Review{Pin: j.Data.Pin, Generation: generation, DataGeneration: t.data.Generation,
		Old: h, Accepted: t.local.tip(), New: next}
	for _, a := range t.data.Attempts {
		if a.Decision.ID != h.Decision.ID && a.Attempt != h.Request.Attempt {
			continue
		}
		if a.Request != h.Request || a.Phase != datajournal.Lost && a.Phase != datajournal.Undispatched {
			return State{}, ErrBlocked
		}
		review.Attempt = a
	}
	// A review can outlive the local evidence on which it was based.
	// Retain the original IDs even if the host reuses its audit buffer.
	line := slices.Clone(t.local.Accepted)
	audit, err := approve(ctx, review)
	if err != nil || !id(audit, 64) || ctx.Err() != nil {
		return State{}, ErrBlocked
	}
	for _, old := range t.state.Closed {
		if old.Audit == audit {
			return State{}, ErrBlocked
		}
	}
	current, err := j.Inspect(ctx, j.Data.Pin)
	if err != nil || current.Head != next.Base || !slices.Equal(line, current.Accepted) {
		return State{}, ErrChanged
	}
	return t.close(ctx, next.ID, audit)
}

func (t *transaction) close(ctx context.Context, review, audit string) (State, error) {
	h := t.state.Hold
	t.state.Closed = append(t.state.Closed, Release{Decision: h.Decision.ID, Attempt: h.Request.Attempt,
		Grant: h.Request.Authority.Grant, Review: review, Audit: audit})
	t.state.Hold = Hold{}
	return t.commit(ctx)
}
