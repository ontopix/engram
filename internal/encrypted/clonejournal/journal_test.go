//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package clonejournal

import (
	"context"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

func TestInvitationAndRestartDuringInstallation(t *testing.T) {
	j := fixture(t, false)
	ctx := t.Context()
	s := observed(t, j)
	if s.Observed.Head != j.Pin.Minimum || s.Installation.Attempt != "" {
		t.Fatal("observation claimed installation")
	}
	s, err := j.BeginInstall(ctx, s.Generation, short("install"))
	must(t, err)
	reopened := read(t, j)
	if !reopened.Installation.pending() || reopened.Installation != s.Installation {
		t.Fatal("lost installation")
	}
	_, err = j.BeginInstall(ctx, s.Generation, short("other"))
	want(t, err, ErrBlocked)
	_, err = j.CompleteInstall(ctx, s.Generation, nil)
	want(t, err, ErrCapability)
	// The receipt and authorization are durable preconditions even if the
	// host can point at a checkout with exactly the expected head.
	refuseUnapproved := func() {
		t.Helper()
		before := read(t, j)
		called := false
		_, err := j.CompleteInstall(ctx, before.Generation, func(context.Context, Pin, Installation) (evidence.Checkpoint, error) {
			called = true
			return j.Pin.Minimum, nil
		})
		want(t, err, ErrBlocked)
		if called || read(t, j).Installation != before.Installation {
			t.Fatal("unapproved installation reached inspection or changed state")
		}
	}
	refuseUnapproved()
	stage := InstallStage{Operation: short("operation"), Digest: hash("range"), Length: 100, Expires: 200,
		ReceiptName: ".engram-e4-" + strings.Repeat("A", 26), ReceiptDigest: [32]byte{1}}
	prepare := func(context.Context) (InstallStage, error) { return stage, nil }
	move := func(context.Context, Observation, Installation) error { return nil }
	s, err = j.StageInstall(ctx, s.Generation, s.Installation.Attempt, stage.Expires, prepare, func(context.Context) error { return nil }, move)
	must(t, err)
	reopened = read(t, j)
	if reopened.Installation.Stage != stage || reopened.Installation.AuthorizedAt == 0 {
		t.Fatal("missing staged authorization")
	}
	_, err = j.CompleteInstall(ctx, s.Generation, func(context.Context, Pin, Installation) (evidence.Checkpoint, error) {
		bad := j.Pin.Minimum
		bad.Tip = hash("unrelated directory")
		return bad, nil
	})
	want(t, err, ErrInvalid)
	if read(t, j).Installation != s.Installation {
		t.Fatal("failed inspection cleared intent")
	}
	s, err = j.CompleteInstall(ctx, s.Generation, func(_ context.Context, p Pin, i Installation) (evidence.Checkpoint, error) {
		if p != j.Pin || i != reopened.Installation {
			t.Fatal("wrong recovery target")
		}
		return j.Pin.Minimum, nil
	})
	must(t, err)
	if s.Installation.CompletedAt == 0 || s.Installation.Head != s.Observed.Head || s.Installation != read(t, j).Installation {
		t.Fatal("lost completion")
	}
	// The integration gate must protect the observed high-water mark
	// independently of any earlier installation time.
	at := int64(120)
	j.Now = func(context.Context) (int64, error) { return at, nil }
	s, err = j.RecheckIntegration(ctx, s.Generation, s.Observed, 180)
	must(t, err)
	at = 110
	_, err = j.RecheckIntegration(ctx, s.Generation, s.Observed, 180)
	want(t, err, ErrTime)
	at = 180
	_, err = j.RecheckIntegration(ctx, s.Generation, s.Observed, 180)
	want(t, err, ErrTime)
	if after := read(t, j); after.TimeFloor != 180 || after.Installation != s.Installation || after.Observed != s.Observed {
		t.Fatal("failed gate changed installation or lost the time floor")
	}
}

func TestCreationReadbackAndExposure(t *testing.T) {
	j := fixture(t, true)
	ctx := t.Context()
	s := prepared(t, j)
	c, r := intents(j.Pin)
	if s.ExposedAt != 0 || s.Release != r {
		t.Fatal("preparation claimed exposure")
	}
	_, err := j.BeginInstall(ctx, s.Generation, short("attempt"))
	want(t, err, ErrBlocked)
	_, err = j.Expose(ctx, s.Generation, nil)
	want(t, err, ErrCapability)
	_, err = j.Expose(ctx, s.Generation, func(ctx context.Context, p Pin, c Creation, r Release) (Comparison, error) {
		proof, _ := compare(ctx, p, c, r)
		proof.Head.Target = hash("substitution")
		return proof, nil
	})
	want(t, err, ErrInvalid)
	s, err = j.Expose(ctx, s.Generation, compare)
	must(t, err)
	if s.ExposedAt == 0 || s.Exposure.Head != c.Authorization || s.Receipt != "" || s.Observed.At != 0 {
		t.Fatal("exposure claimed inclusion")
	}
	_, err = j.Expose(ctx, s.Generation, compare)
	want(t, err, ErrBlocked)
	// Simulate a lost response and failed restricted read-back. The
	// controller must retain P1 and exposure before requesting more input.
	scan := func(_ context.Context, f wire.RestrictiveFloor, k Keep) (Audit, error) {
		if !f.Creation {
			t.Fatal("promoted A1 to audited base")
		}
		if err := grantA1(c, k); err != nil {
			return Audit{}, err
		}
		p := wire.Restriction{Kind: wire.Policy, Sequence: 2, OID: r.PolicyCommit, ID: r.Result.Policy, PolicyID: r.Result.Policy,
			Revision: 1, Epoch: 1, PreventiveOnly: true}
		if err := k(p, []Link{{wire.Policy, p.OID, p.ID, c.Authorization.Commit, c.Authorization.Record}}); err != nil {
			return Audit{}, err
		}
		return Audit{Head: r.Result, Digest: hash("verified D1"), PolicyExpires: r.PolicyExpires,
			Tail: []Link{{wire.Data, r.Result.Commit, r.Result.Record, p.OID, p.ID}}}, nil
	}
	_, err = j.Receive(ctx, s.Generation, scan)
	want(t, err, ErrBlocked)
	s = read(t, j)
	if len(s.Holds) != 2 || !s.Holds[1].PreventiveOnly || s.Observed.At != 0 || s.ExposedAt == 0 {
		t.Fatal("failed read-back cleared holds")
	}
	s, err = j.Receive(ctx, s.Generation, func(ctx context.Context, f wire.RestrictiveFloor, k Keep) (Audit, error) {
		a, err := scan(ctx, f, k)
		a.Receipt = hash("authenticated receipt")
		return a, err
	})
	must(t, err)
	if len(s.Holds) != 0 || s.Observed.Head != r.Result || s.ExposedAt == 0 || s.Receipt == "" || s.Installation.Attempt != "" {
		t.Fatal("incorrect inclusion")
	}
}

func TestNoImplicitReleaseOrResend(t *testing.T) {
	j := fixture(t, true)
	ctx := t.Context()
	s := bootstrap(t, j)
	c, r := intents(j.Pin)
	bad := c
	bad.Recipients = []string{c.Recipients[0], c.Recipients[0]}
	_, err := j.PrepareCreation(ctx, s.Generation, bad)
	want(t, err, ErrInvalid)
	bad.Recipients = make([]string, wire.MaxWriters+2)
	_, err = j.PrepareCreation(ctx, s.Generation, bad)
	want(t, err, ErrLimit)
	s, err = j.PrepareCreation(ctx, s.Generation, c)
	must(t, err)
	_, err = j.PrepareCreation(ctx, s.Generation, c)
	want(t, err, ErrBlocked)
	_, err = j.PrepareRelease(ctx, s.Generation, r)
	want(t, err, ErrBlocked)
	_, err = j.Expose(ctx, s.Generation, compare)
	want(t, err, ErrBlocked)
	s, err = j.Receive(ctx, s.Generation, func(_ context.Context, _ wire.RestrictiveFloor, k Keep) (Audit, error) {
		return Audit{Head: c.Authorization}, grantA1(c, k)
	})
	must(t, err)
	badRelease := r
	badRelease.Result.Tip = hash("other tip")
	_, err = j.PrepareRelease(ctx, s.Generation, badRelease)
	want(t, err, ErrInvalid)
	s, err = j.PrepareRelease(ctx, s.Generation, r)
	must(t, err)
	_, err = j.PrepareRelease(ctx, s.Generation, r)
	want(t, err, ErrBlocked)
	for _, mutate := range []func(*Comparison){
		func(p *Comparison) { p.Attempt = short("other") },
		func(p *Comparison) { p.Head.Destination = hash("other") },
		func(p *Comparison) { p.Digest = "" },
	} {
		_, err := j.Expose(ctx, s.Generation, func(ctx context.Context, p Pin, c Creation, r Release) (Comparison, error) {
			proof, _ := compare(ctx, p, c, r)
			mutate(&proof)
			return proof, nil
		})
		want(t, err, ErrInvalid)
	}
	if read(t, j).ExposedAt != 0 {
		t.Fatal("unverified release")
	}
}

func TestFailedRefreshDoesNotEnableInstall(t *testing.T) {
	j := fixture(t, false)
	s := observed(t, j)
	_, err := j.Receive(t.Context(), s.Generation, func(context.Context, wire.RestrictiveFloor, Keep) (Audit, error) {
		return Audit{}, privateFailure
	})
	want(t, err, ErrInvalid)
	after := read(t, j)
	if after.Observed != s.Observed || !after.RefreshRequired {
		t.Fatal("lost prior observation")
	}
	_, err = j.BeginInstall(t.Context(), after.Generation, short("install"))
	want(t, err, ErrBlocked)
}
