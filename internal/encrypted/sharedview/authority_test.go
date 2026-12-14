//go:build darwin && arm64 && !ios && ed25519lab

package sharedview_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/sharedview"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

func TestHIndependentPinAndPrivateAuthority(t *testing.T) {
	ctx := t.Context()
	f := laboratory(t, "sha1")
	v := f.refresh(t)
	for _, mutate := range []func(*clonejournal.Journal){
		func(j *clonejournal.Journal) { j.Pin.Grant.Recipient = hash("other") },
		func(j *clonejournal.Journal) { j.Pin.Approval = hash("repository supplied") },
		func(j *clonejournal.Journal) { j.Pin.Checkout = hash("relocation") },
		func(j *clonejournal.Journal) { j.Pin.Root = hash("root from Git"); j.Pin.Minimum.Root = j.Pin.Root },
		func(j *clonejournal.Journal) { j.Anchor = &slot{} },
		func(j *clonejournal.Journal) { j.Now = nil },
		func(j *clonejournal.Journal) { j.Dir = f.source },
	} {
		j := f.j
		mutate(&j)
		c := sharedview.New(j, f.approve)
		_, err := c.Status(ctx)
		want(t, err, sharedview.ErrState)
		_, err = c.Offline(ctx, f.r)
		want(t, err, sharedview.ErrState)
		_, err = c.Refresh(ctx, f.receive)
		want(t, err, sharedview.ErrState)
	}
	for _, mutate := range []func(*sharedview.Received){
		func(r *sharedview.Received) { r.Checkpoint.Destination = hash("substitution") },
		func(r *sharedview.Received) { r.Checkpoint.Record = hash("other record") },
		func(r *sharedview.Received) { r.Checkpoint.Policy = hash("other policy") },
		func(r *sharedview.Received) { r.Digest = hash("other audit") },
		func(r *sharedview.Received) { r.Expires++ },
		func(r *sharedview.Received) { r.Data = nil },
	} {
		r := f.r
		mutate(&r)
		_, err := f.c.Offline(ctx, r)
		want(t, err, sharedview.ErrData)
	}
	c := sharedview.New(f.j, nil)
	_, err := c.Refresh(ctx, f.receive)
	want(t, err, sharedview.ErrDenied)
	f.deny = sharedview.Read
	file, err := v.ReadFile(ctx, name)
	want(t, err, sharedview.ErrDenied)
	snap, err := v.Snapshot(ctx)
	want(t, err, sharedview.ErrDenied)
	if file.Data != nil || snap.Tree != nil || f.calls != 1 {
		t.Fatal("prior read bypassed current authority")
	}
	f.deny = sharedview.Inspect
	status, err := f.c.Status(ctx)
	want(t, err, sharedview.ErrDenied)
	if status != (sharedview.Report{}) {
		t.Fatal("unauthorized inspection")
	}
}

func TestPExpiryAndClockRegression(t *testing.T) {
	ctx := t.Context()
	f := laboratory(t, "sha256")
	v := f.refresh(t)
	f.export = filepath.Join(private(t), "snapshot")
	f.expires = f.clock
	_, err := f.c.Status(ctx)
	want(t, err, sharedview.ErrTime)
	_, err = f.c.Offline(ctx, f.r)
	want(t, err, sharedview.ErrTime)
	f.expires = 600
	f.clock = f.r.Expires
	status, err := f.c.Status(ctx)
	must(t, err)
	if status.Restriction != sharedview.Public(sharedview.ErrTime) || status.ReadCommit != "" {
		t.Fatal("expired view presented as readable")
	}
	_, err = f.c.Offline(ctx, f.r)
	want(t, err, sharedview.ErrTime)
	_, err = f.c.Refresh(ctx, f.receive)
	want(t, err, sharedview.ErrTime)
	want(t, v.Export(ctx, f.export), sharedview.ErrTime)
	f.clock--
	_, err = f.c.Offline(ctx, f.r)
	want(t, err, sharedview.ErrTime)
	f.clock = 99
	_, err = sharedview.New(f.j, f.approve).Status(ctx)
	want(t, err, sharedview.ErrTime)
	if _, e := os.Lstat(f.export); !os.IsNotExist(e) || f.calls != 1 {
		t.Fatal("expired operation escaped")
	}
}

// Append a checked A2, optionally followed by P2. A failed policy audit
// must retain the denial even though the last data and receipt still exist.
func (f *fixture) change(pending, denied bool) sharedview.Receive {
	return func(ctx context.Context, j clonejournal.Journal, g uint64) (clonejournal.State, sharedview.Received, error) {
		h := f.r.Checkpoint
		r := f.r
		s, err := j.Receive(ctx, g, func(_ context.Context, _ wire.RestrictiveFloor, keep clonejournal.Keep) (clonejournal.Audit, error) {
			a := wire.Restriction{Kind: wire.Authorize, OID: hash("A2"), ID: hash("authorization"), PolicyID: h.Policy,
				Sequence: 4, Revision: 1, Epoch: 1, Target: hash("proposal"), Deadline: 200}
			if err := keep(a, []clonejournal.Link{{Kind: a.Kind, Commit: a.OID, Record: a.ID, Parent: h.Commit, Previous: h.Record}}); err != nil {
				return clonejournal.Audit{}, err
			}
			head := &r.Checkpoint
			head.Sequence, head.Commit, head.Record, head.Target, head.Deadline = a.Sequence, a.OID, a.ID, a.Target, a.Deadline
			if !pending {
				p := wire.Restriction{Kind: wire.Policy, OID: hash("P2"), ID: hash("new policy"), PolicyID: hash("new policy"), Sequence: 5, Revision: 2, Epoch: 2}
				if err := keep(p, []clonejournal.Link{{Kind: p.Kind, Commit: p.OID, Record: p.ID, Parent: a.OID, Previous: a.ID}}); err != nil {
					return clonejournal.Audit{}, err
				}
				if denied {
					return clonejournal.Audit{}, failure
				}
				head.Sequence, head.Commit, head.Record, head.Policy = p.Sequence, p.OID, p.ID, p.PolicyID
				head.Revision, head.Epoch, head.Target, head.Deadline = 2, 2, "", 0
			}
			r.Digest = hash("new audit")
			return clonejournal.Audit{Floor: h, Head: *head, Digest: r.Digest, PolicyExpires: r.Expires}, nil
		})
		return s, r, err
	}
}

func TestPRestrictionsAndRollback(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		label            string
		pending          bool
		refresh, blocked error
	}{{"pending", true, sharedview.ErrPending, sharedview.ErrPending}, {"denied", false, sharedview.ErrRefresh, sharedview.ErrBlocked}} {
		t.Run(tc.label, func(t *testing.T) {
			f := laboratory(t, "sha1")
			v := f.refresh(t)
			path := filepath.Join(f.j.Dir, "state")
			old, err := os.ReadFile(path)
			must(t, err)
			_, err = f.c.Refresh(ctx, f.change(tc.pending, true))
			want(t, err, tc.refresh)
			_, err = f.c.Refresh(ctx, f.receive)
			want(t, err, tc.blocked)
			_, err = f.c.Offline(ctx, f.r)
			want(t, err, tc.blocked)
			status, err := f.c.Status(ctx)
			must(t, err)
			if f.calls != 1 || status.Observed != f.r.Checkpoint || status.Restriction != sharedview.Public(tc.blocked) ||
				status.ReadCommit != "" || status.IntegratedAt != 0 {
				t.Fatal("invalid held status")
			}
			f.export = filepath.Join(private(t), "plaintext")
			want(t, v.Export(ctx, f.export), sharedview.ErrState)
			must(t, os.WriteFile(path, old, 0600))
			c := sharedview.New(f.j, f.approve)
			_, err = c.Status(ctx)
			want(t, err, sharedview.ErrState)
			_, err = c.Offline(ctx, f.r)
			want(t, err, sharedview.ErrState)
			_, err = c.Refresh(ctx, f.receive)
			want(t, err, sharedview.ErrState)
			if f.calls != 1 {
				t.Fatal("restored journal reached transport")
			}
		})
	}
}

func TestPPolicyOnlyChangeInvalidatesView(t *testing.T) {
	ctx := t.Context()
	f := laboratory(t, "sha1")
	v := f.refresh(t)
	current, err := f.c.Refresh(ctx, f.change(false, false))
	must(t, err)
	old, next := v.Report(), current.Report()
	if old.ReadCommit != next.ReadCommit || old.SnapshotID != next.SnapshotID || old.Observed.Policy == next.Observed.Policy ||
		next.Observed.Revision != 2 || next.Observed.Epoch != 2 || next.IntegratedAt != 0 {
		t.Fatal("policy change lost at equal inner tip")
	}
	_, err = f.c.Offline(ctx, f.r)
	want(t, err, sharedview.ErrData)
	_, err = v.ReadFile(ctx, name)
	want(t, err, sharedview.ErrState)
}

func TestPPendingInstallDuringPrivateRead(t *testing.T) {
	ctx := t.Context()
	f := laboratory(t, "sha1")
	v := f.refresh(t)
	checks := 0
	f.hook = func(q sharedview.Request) {
		checks++
		if checks == 2 {
			_, err := f.j.BeginInstall(ctx, q.Generation, hash("install")[:32])
			must(t, err)
		}
	}
	file, err := v.ReadFile(ctx, name)
	want(t, err, sharedview.ErrState)
	if file.Data != nil {
		t.Fatal("private bytes released across generation change")
	}
	f.hook = nil
	_, err = f.c.Offline(ctx, f.r)
	want(t, err, sharedview.ErrBlocked)
	_, err = f.c.Refresh(ctx, f.receive)
	want(t, err, sharedview.ErrBlocked)
	status, err := f.c.Status(ctx)
	must(t, err)
	if status.IntegratedAt != 0 || status.Integrated.Tip != "" || status.Restriction != "restricted" || f.calls != 1 {
		t.Fatal("pending installation treated as complete")
	}
}
