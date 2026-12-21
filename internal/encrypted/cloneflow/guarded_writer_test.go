//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/bindinggate"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/decisionhold"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/journalstore"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/pullflow"
)

// The original directory is locked throughout the exercise. Neither the
// decision inspector nor its journals are given a remote observation callback.
func newDecisionJournal(t *testing.T, h *incrementHost, data datajournal.Journal, acquired clonejournal.Journal) decisionhold.Journal {
	t.Helper()
	images, err := journalstore.Admin(private(t))
	must(t, err)
	j := decisionhold.Journal{Data: data, Images: images, Anchor: &witness{}}
	j.Inspect = func(ctx context.Context, p datajournal.Pin) (decisionhold.Local, error) {
		var zero decisionhold.Local
		if p != h.pin || p.Binding != acquired.Pin.Binding || p.Branch != acquired.Pin.Branch ||
			p.Checkout != acquired.Pin.Checkout || acquired.Pin.Grant != h.f.author.Grant || !h.readAllowed {
			return zero, ErrTrust
		}
		info, err := os.Stat(h.f.origin)
		if err != nil || !os.SameFile(info, h.root) {
			return zero, ErrTrust
		}
		id, err := checkout.DestinationID(h.f.origin)
		if err != nil || id != p.Checkout {
			return zero, ErrTrust
		}
		store, err := managedread.Open(ctx, h.f.origin)
		if err != nil || pullflow.RequireIdle(store.Repository()) != nil {
			return zero, ErrTrust
		}
		status, err := store.Status(ctx)
		if err != nil || status.Accepted.Ref == nil || *status.Accepted.Ref != p.Branch ||
			status.Accepted.Commit == nil || status.Upstream != nil {
			return zero, ErrTrust
		}
		line, err := store.AuditAccepted(ctx)
		if err != nil || line.Tip != *status.Accepted.Commit || line.Validation.HasErrors() || !line.Raw.Complete {
			return zero, ErrAudit
		}
		s, err := acquired.Read(ctx)
		if err != nil || s.Observed.At == 0 || s.Observed.Head.Binding != p.Binding || s.Receiving ||
			s.RefreshRequired || s.Pending.At != 0 || s.Conflict.Kind != "" || len(s.Holds) != 0 ||
			s.Installation.Attempt != "" && s.Installation.CompletedAt == 0 || h.checkAdministration(ctx) != nil {
			return zero, ErrTrust
		}
		at, err := h.Now(ctx)
		if err != nil || at < s.TimeFloor || at >= s.Observed.PolicyExpires {
			return zero, ErrTrust
		}
		out := decisionhold.Local{Head: s.Observed.Head}
		for _, c := range line.Raw.Commits {
			out.Accepted = append(out.Accepted, c.ID)
		}
		return out, nil
	}
	_, err = j.Create(t.Context())
	must(t, err)
	return j
}

func TestGuardedIncrementLostAcknowledgment(t *testing.T) {
	exerciseIncrement(t, "sha1", "sha256", "guarded")
}

func TestGuardedIncrementPolicyOnlyChange(t *testing.T) {
	exerciseIncrement(t, "sha256", "sha1", "guarded-policy")
}

// A normal permission, even explicitly authorized after acceptance, cannot
// release this range. Check both the observation journal and the export gate.
func assertOrdinaryBlocked(t *testing.T, w *incrementalWriter, host *incrementHost, base evidence.Checkpoint, tip gitraw.OID) {
	t.Helper()
	ctx := t.Context()
	before, err := w.acquisition.Read(ctx)
	must(t, err)
	req, _ := host.authorize(t, w, base, tip)
	data, err := w.decisions.Data.Read(ctx)
	must(t, err)
	_, draft, err := w.prepare(ctx, data.Generation, req, func(context.Context, evidence.Checkpoint) (*bundle.Verified, error) {
		t.Fatal("ordinary publication reached export under a guard")
		return nil, ErrTrust
	})
	if !errors.Is(err, datajournal.ErrBlocked) || draft != nil {
		t.Fatalf("ordinary publication did not stop at the guard: %v", err)
	}
	after, err := w.acquisition.Read(ctx)
	must(t, err)
	if after.Generation != before.Generation || after.Observed != before.Observed {
		t.Fatal("denied publication observed the remote")
	}
}

func guardedDecision(base evidence.Checkpoint) datajournal.Decision {
	return datajournal.Decision{ID: nonce(), Profile: wire.Profile, Base: base, Freshness: datajournal.Continuity}
}

func exerciseGuarded(t *testing.T, w *incrementalWriter, host *incrementHost, tx *lostDataReply, published publication, fault string) {
	t.Helper()
	ctx, j := t.Context(), w.decisions
	initial := published.release.Result
	d := guardedDecision(initial)
	permission := bindSource(t, w, host, published)
	s, err := j.Read(ctx)
	must(t, err)
	var tip gitraw.OID
	if fault != "guarded-policy" {
		reservation, err := j.Reserve(ctx, s.Generation, d, initial.Tip)
		must(t, err)
		tip = incrementSource(t, host.f, "Synthetic protected acceptance")
		s, err = reservation.Bind(ctx, tip.String())
		must(t, err)
		if !s.Active() || s.Hold.Decision != d || s.Hold.Base != initial.Tip || s.Hold.Tip != tip.String() {
			t.Fatal("missing protected range after local acceptance")
		}
		assertOrdinaryBlocked(t, w, host, initial, tip)
	} else {
		// The separate administrator advances A/P while this writer has
		// previously accepted work. The original observation is still D1.
		tip = incrementSource(t, host.f, "Already accepted before a policy change")
		admin := membershipStart(t, host.f, published)
		change := admin.membershipReview(t, true)
		change.membershipAuthorize(t, "")
		change.membershipActivate(t, "")
		if admin.state.Floor.Tip != initial.Tip || admin.state.Floor.Policy == initial.Policy {
			t.Fatal("expected a policy-only change")
		}
		host.administration = admin.j
	}
	req, export := host.authorizeDecision(t, w, initial, tip, d)
	permission.grant = bindinggate.Request{ID: req.Authority.Grant, Decision: d.ID, Tip: tip.String(),
		Mode: bindinggate.Guarded, Action: bindinggate.Publish, Expires: req.Authority.Expires}
	must(t, w.permission.Grant(ctx, permission.grant))
	data, err := j.Data.Read(ctx)
	must(t, err)
	if fault == "guarded-replaced" || fault == "guarded-dispatch" {
		var draft *preparedIncrement
		if fault == "guarded-dispatch" {
			data, draft, err = w.prepare(ctx, data.Generation, req, export)
			must(t, err)
		}
		before, err := w.acquisition.Read(ctx)
		must(t, err)
		replaceGuardedRef(t, host, tip.String())
		if fault == "guarded-replaced" {
			_, draft, err = w.prepare(ctx, data.Generation, req, export)
			if draft != nil {
				t.Fatal("prepared data for a replaced branch")
			}
		} else {
			_, err = w.handoff(ctx, data, draft, tx, hash([]byte(nonce())))
		}
		if !errors.Is(err, ErrTrust) || tx.calls != 0 {
			t.Fatalf("replaced branch did not stop publication: %v", err)
		}
		after, err := w.acquisition.Read(ctx)
		must(t, err)
		held, err := j.Read(ctx)
		must(t, err)
		retained, err := j.Data.Read(ctx)
		must(t, err)
		if after.Generation != before.Generation || !held.Active() || held.Hold.Decision != d ||
			held.Hold.Tip != tip.String() || retained.Last() != data.Last() {
			t.Fatal("branch replacement reached observation or changed a protected obligation")
		}
		return
	}
	if fault == "guarded-policy" {
		_, draft, err := w.prepare(ctx, data.Generation, req, func(context.Context, evidence.Checkpoint) (*bundle.Verified, error) {
			t.Fatal("guard replaced its policy before export")
			return nil, ErrChanged
		})
		if !errors.Is(err, datajournal.ErrBlocked) || draft != nil || tx.calls != 0 {
			t.Fatalf("changed base reached publication: %v", err)
		}
		observed, err := w.acquisition.Read(ctx)
		must(t, err)
		s, err = j.Read(ctx)
		must(t, err)
		data, err = j.Data.Read(ctx)
		must(t, err)
		if !s.Active() || s.Hold.Request != req || s.Hold.Base != initial.Tip || s.Hold.Tip != tip.String() ||
			len(data.Attempts) != 0 || observed.Observed.Head.Tip != initial.Tip || observed.Observed.Head.Policy == initial.Policy {
			t.Fatal("lost hold or changed the guarded base after a failed precondition")
		}
		assertOrdinaryBlocked(t, w, host, observed.Observed.Head, tip)
		descendant := incrementSource(t, host.f, "Later ordinary work")
		assertOrdinaryBlocked(t, w, host, observed.Observed.Head, descendant)
		checkClean(t, host.f.origin, descendant.String())
		return
	}
	prepared, draft, err := w.prepare(ctx, data.Generation, req, export)
	must(t, err)
	held, err := j.Read(ctx)
	must(t, err)
	if held.Hold.Request != req || prepared.Last().Request != req || draft == nil {
		t.Fatal("lost guard between preparation and transfer")
	}
	_, err = w.handoff(ctx, prepared, draft, tx, hash([]byte(nonce())))
	if !tx.accepted || tx.calls != 1 || err == nil {
		t.Fatal("expected an accepted child and lost reply")
	}
	// Reconcile through an independently opened controller without a
	// signing function. Only the authenticated child may close this hold.
	pending, err := j.Data.Read(ctx)
	must(t, err)
	if pending.Last().Phase != datajournal.Unknown {
		t.Fatal("lost unknown guarded attempt")
	}
	if _, err := j.Confirm(ctx, held.Generation, d.ID); !errors.Is(err, decisionhold.ErrBlocked) {
		t.Fatal("released protected work without inclusion")
	}
	reader := incrementalWriter{reader: w.reader, acquisition: w.acquisition, decisions: j, member: w.member}
	confirmed, err := reader.reconcile(ctx, pending.Generation, req.Attempt)
	must(t, err)
	closed, err := j.Confirm(ctx, held.Generation, d.ID)
	must(t, err)
	if closed.Active() || len(closed.Closed) != 1 || closed.Closed[0].Decision != d.ID ||
		closed.Closed[0].Audit != confirmed.Last().Receipt.Audit || confirmed.Last().Phase != datajournal.Confirmed ||
		confirmed.Last().Receipt.Head.Tip != tip.String() || tx.calls != 1 {
		t.Fatal("guarded release lacked unique verified inclusion")
	}
	if _, err := j.Confirm(ctx, closed.Generation, d.ID); !errors.Is(err, decisionhold.ErrBlocked) {
		t.Fatal("confirmed a decision twice")
	}
	checkClean(t, host.f.origin, tip.String())
}
