//go:build darwin && arm64 && !ios && ed25519lab

package decisionhold

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/offlinepull"
	"github.com/ontopix/engram/internal/gitraw"
)

func (f *fixture) divergent() offlinepull.Decision {
	f.local.Head.Sequence++
	f.local.Head.Commit = hash("remote")
	f.local.Head.Record = hash("remote record")
	f.local.Head.Tip = commit("remote").String()
	line := f.local.Accepted
	return offlinepull.Decision{Target: offlinepull.Target{Root: f.root, Branch: f.pin.Branch, Checkpoint: f.local.Head,
		Original: line[len(line)-1]}, Action: offlinepull.Integrate, Common: line[0], Transform: line[1:]}
}

func TestBridgeRejectsOriginalTransformAndPreservesHoldOnAbort(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	f.local.Accepted = f.local.Accepted[:2]
	r := f.reserve(t)
	f.local.Accepted = append(f.local.Accepted, commit("tip"))
	bound, err := r.Bind(ctx, f.local.tip())
	must(t, err)
	f.local.Accepted = append(f.local.Accepted, commit("descendant"))
	d := f.divergent()
	bridge := offlinepull.Bridge{Guard: f.open(t).Guard}
	for _, action := range []offlinepull.Action{offlinepull.Integrate, offlinepull.Continue} {
		d.Action = action
		if action == offlinepull.Continue {
			d.Replay[0] = 1
		}
		for _, sources := range [][]gitraw.OID{
			f.local.Accepted[1:],                    // reconstruct
			{commit("local"), commit("descendant")}, // skip as satisfied
			{commit("local")},                       // drop suffix
			{commit("descendant")},                  // omit prefix
			{commit("rewritten")},                   // substitute reconstructed IDs
			nil,                                     // claim every change is already satisfied
		} {
			d.Transform = sources
			denied(t, bridge.Guard(ctx, d))
		}
	}
	d.Action = offlinepull.Abort
	d.Transform = f.local.Accepted[1:]
	must(t, bridge.Guard(ctx, d))
	d.Transform = d.Transform[1:]
	denied(t, bridge.Guard(ctx, d))
	if got := f.state(t); got.Generation != bound.Generation || got.Hold != bound.Hold {
		t.Fatal("abort changed obligation")
	}
	f.blocked(t)

	d.Action, d.Replay, d.Transform = offlinepull.Continue, [32]byte{1}, f.local.Accepted[1:]
	_, err = f.open(t).Reconsider(ctx, bound.Generation, f.next(), approved)
	must(t, err)
	must(t, bridge.Guard(ctx, d))
	d.Transform = d.Transform[1:]
	denied(t, bridge.Guard(ctx, d))
}

func TestBridgeNoImplicitRelease(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	j := f.open(t)
	_, err := j.Prepare(ctx, 1, 1, f.r, func(context.Context, datajournal.Pin, datajournal.Request) (datajournal.Proposal, error) {
		return datajournal.Proposal{}, private
	})
	denied(t, err)
	d := offlinepull.Decision{Target: offlinepull.Target{Root: f.root, Branch: f.pin.Branch,
		Checkpoint: f.local.Head, Original: commit("tip")}, Action: offlinepull.Integrate, Common: commit("base")}
	must(t, j.Guard(ctx, d)) // original branch is already ahead
	d.Common = d.Original
	f.local.Head = f.proposal(f.r).Child.Head
	d.Checkpoint = f.local.Head
	must(t, j.Guard(ctx, d)) // matching tips cannot clear a hold
	f.blocked(t)
	for _, change := range []func(*offlinepull.Decision){
		func(d *offlinepull.Decision) { d.Root = filepath.Join(filepath.Dir(f.root), "replacement") },
		func(d *offlinepull.Decision) { d.Branch = "refs/heads/another" },
		func(d *offlinepull.Decision) { d.Action = offlinepull.Continue },
		func(d *offlinepull.Decision) { d.Replay[0] = 1 },
		func(d *offlinepull.Decision) { d.Original = commit("other") },
		func(d *offlinepull.Decision) { d.Checkpoint.Destination = hash("other") },
		func(d *offlinepull.Decision) { d.Checkpoint = policy(d.Checkpoint) },
		func(d *offlinepull.Decision) { d.Common = gitraw.OID{} },
	} {
		altered := d
		change(&altered)
		denied(t, j.Guard(ctx, altered))
	}
	f.holds.fault = "lost"
	denied(t, j.Guard(ctx, d))
}

func TestBridgePendingAndUncertain(t *testing.T) {
	f := newFixture(t)
	f.reserve(t)
	d := f.divergent()
	d.Action, d.Replay = offlinepull.Abort, [32]byte{1}
	denied(t, f.open(t).Guard(t.Context(), d))

	f = newFixture(t)
	j := f.open(t)
	_, err := j.Protected().Prepare(t.Context(), 1, f.ordinary(false), f.build)
	must(t, err)
	denied(t, j.Guard(t.Context(), f.divergent()))
}
