//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package clonejournal

import (
	"context"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/evidence"
)

func TestStageRequiresExactPendingIntent(t *testing.T) {
	j := fixture(t, false)
	ctx := t.Context()
	attempt := short("local installation")
	s, err := j.BeginInstall(ctx, observed(t, j).Generation, attempt)
	must(t, err)
	stage := InstallStage{Operation: short("operation"), Digest: hash("range"), Length: 100, Expires: 200,
		ReceiptName: ".engram-e4-" + strings.Repeat("A", 26), ReceiptDigest: [32]byte{1}}
	prepare := func(context.Context) (InstallStage, error) { return stage, nil }
	recheck := func(context.Context) error { return nil }
	calls := 0
	move := func(ctx context.Context, o Observation, i Installation) error {
		calls++
		if o != s.Observed || i.Attempt != attempt || i.Stage != stage || i.AuthorizedAt == 0 || i.CompletedAt != 0 {
			t.Fatal("wrong installation handoff")
		}
		return privateFailure
	}
	_, err = j.StageInstall(ctx, s.Generation, attempt, stage.Expires, prepare, nil, move)
	want(t, err, ErrCapability)
	_, err = j.StageInstall(ctx, s.Generation, short("other"), stage.Expires, prepare, recheck, move)
	want(t, err, ErrBlocked)
	for _, change := range []func(*InstallStage){
		func(r *InstallStage) { r.ReceiptName = "../work" },
		func(r *InstallStage) { r.ReceiptDigest = [32]byte{} },
		func(r *InstallStage) { r.Expires++ },
		func(r *InstallStage) { r.Operation = "" },
		func(r *InstallStage) { r.Length = 0 },
		func(r *InstallStage) { r.Digest = "" },
		func(r *InstallStage) { r.Base = s.Observed.Head.Tip },
	} {
		_, err = j.StageInstall(ctx, s.Generation, attempt, stage.Expires, func(context.Context) (InstallStage, error) {
			bad := stage
			change(&bad)
			return bad, nil
		}, recheck, move)
		want(t, err, ErrInvalid)
	}
	if calls != 0 || read(t, j).Installation != s.Installation {
		t.Fatal("accepted invalid staging")
	}
	_, err = j.StageInstall(ctx, s.Generation, attempt, stage.Expires, prepare, recheck, move)
	want(t, err, ErrInvalid)
	pending := read(t, j)
	if pending.Installation.Stage != stage || !pending.Installation.pending() {
		t.Fatal("uncertainty lost receipt")
	}
	_, err = j.StageInstall(ctx, pending.Generation, attempt, stage.Expires, prepare, recheck, move)
	want(t, err, ErrBlocked)
	if calls != 1 {
		t.Fatal("repeated handoff")
	}
}

func TestExpiryBetweenApprovalAndMove(t *testing.T) {
	j := fixture(t, false)
	ctx := t.Context()
	s, err := j.BeginInstall(ctx, observed(t, j).Generation, short("local"))
	must(t, err)
	// Permission becomes durable after the receipt. At the final gate there
	// is less than one full second left on the host's lower-resolution clock.
	j.Now = func(context.Context) (int64, error) {
		if j.Anchor.(*slot).seal.Generation == s.Generation+2 {
			return 199, nil
		}
		return 100, nil
	}
	_, err = j.StageInstall(ctx, s.Generation, s.Installation.Attempt, 200, func(ctx context.Context) (InstallStage, error) {
		return InstallStage{Operation: short("operation"), Digest: hash("range"), Length: 1, Expires: 200,
			ReceiptName: ".engram-e4-" + strings.Repeat("A", 26), ReceiptDigest: [32]byte{1}}, nil
	}, func(context.Context) error { return nil }, func(context.Context, Observation, Installation) error {
		t.Fatal("expired handoff")
		return nil
	})
	want(t, err, ErrTime)
	after := read(t, j)
	if after.TimeFloor != 199 || !after.Installation.pending() {
		t.Fatal("lost expiry evidence")
	}
}

func TestStageWithoutAuthorizationCannotComplete(t *testing.T) {
	ctx := t.Context()
	j := fixture(t, false)
	s, err := j.BeginInstall(ctx, observed(t, j).Generation, short("install"))
	must(t, err)
	stage := InstallStage{Operation: short("id"), Digest: hash("data"), Length: 100, Expires: 200,
		ReceiptName: ".engram-e4-" + strings.Repeat("B", 26), ReceiptDigest: [32]byte{2}}
	_, err = j.StageInstall(ctx, s.Generation, s.Installation.Attempt, stage.Expires,
		func(context.Context) (InstallStage, error) { return stage, nil },
		func(context.Context) error { return privateFailure },
		func(context.Context, Observation, Installation) error {
			t.Fatal("moved after failed recheck")
			return nil
		})
	want(t, err, ErrInvalid)
	pending := read(t, j)
	if pending.Installation.Stage != stage || pending.Installation.AuthorizedAt != 0 {
		t.Fatal("wrong interrupted stage")
	}
	_, err = j.CompleteInstall(ctx, pending.Generation, func(context.Context, Pin, Installation) (evidence.Checkpoint, error) {
		t.Fatal("inspected before durable authorization")
		return j.Pin.Minimum, nil
	})
	want(t, err, ErrBlocked)
	if read(t, j).Installation != pending.Installation {
		t.Fatal("lost incomplete stage")
	}
}

func TestRecordedInstallationWindow(t *testing.T) {
	j := fixture(t, false)
	s := observed(t, j)
	o := s.Observed
	stage := InstallStage{Operation: short("id"), Digest: hash("range"), Length: 2, Expires: 200,
		ReceiptName: ".engram-e4-" + strings.Repeat("C", 26), ReceiptDigest: [32]byte{3}}
	good := Installation{Attempt: short("install"), Head: o.Head, Stage: stage, StartedAt: 101, AuthorizedAt: 102}
	if !good.authorized(o, 110) {
		t.Fatal("valid authorization denied")
	}
	for _, change := range []func(*Installation){
		func(i *Installation) { i.Stage.ReceiptDigest = [32]byte{} },
		func(i *Installation) { i.StartedAt = o.At - 1 },
		func(i *Installation) { i.AuthorizedAt = i.StartedAt - 1 },
		func(i *Installation) { i.AuthorizedAt = 111 },
		func(i *Installation) { i.Stage.Expires = i.AuthorizedAt },
		func(i *Installation) { i.Head.Tip = hash("other") },
	} {
		bad := good
		change(&bad)
		if bad.authorized(o, 110) {
			t.Fatal("invalid historical authorization")
		}
	}
	o.PolicyExpires = good.AuthorizedAt
	if good.authorized(o, 110) {
		t.Fatal("policy expired at authorization")
	}
}
