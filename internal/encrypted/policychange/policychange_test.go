//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package policychange

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

func hash(s string) string { return digest([]byte(s)) }
func mandate(s string) Mandate {
	return Mandate{Attempt: hash(s)[:32], Scope: hash("scope " + s), Expires: 900}
}

func base() evidence.Checkpoint {
	return evidence.Checkpoint{
		Binding:  evidence.Binding{Channel: hash("channel")[:32], Destination: hash("endpoint"), Root: digest(make([]byte, 32)), Ref: "refs/heads/lab", Outer: "sha256", Inner: "sha1"},
		Sequence: 3, Commit: hash("commit"), Record: hash("record"), Policy: hash("policy"), Revision: 1, Epoch: 1, Tip: hash("tip")[:40],
	}
}

func preflight() Input {
	b := base()
	return Input{
		RetiredTargets: []string{},
		Base:           b, Active: access.Directory{Scope: access.Scope{Channel: b.Channel, Revision: 1, Epoch: 1}, Recipient: "epoch", Recovery: "offline", Expires: 200},
		Review:        Review{Mandate: mandate("review"), Parent: b, Directory: hash("directory"), Epochs: []string{hash("epoch")}},
		Administrator: make(ed25519.PublicKey, 32), Age: new(ageprovider.Provider), Approval: new(access.Approval), Ring: new(access.Ring),
		Deadline: 210, Limits: wire.Limits{Records: 2, Bytes: 1 << 20},
		Now:               func(context.Context) (int64, error) { panic("clock reached") },
		SignAuthorization: func(context.Context, string, []byte) ([]byte, error) { panic("signer reached") },
	}
}

func TestInvalidBaseAndMissingCapabilities(t *testing.T) {
	ctx := t.Context()
	for _, in := range []Input{{}, preflight()} {
		if e, p, err := Build(ctx, in); err != ErrCapability || p != nil || e.Record != nil {
			t.Fatal("missing native capability")
		}
	}
	for _, mutate := range []func(*Input){
		func(in *Input) { in.Base.Sequence = 1 },
		func(in *Input) { in.Base.Sequence = 2 },
		func(in *Input) { in.Base.Target = hash("pending") },
		func(in *Input) { in.Base.Tip = hash("wrong width") },
		func(in *Input) { in.Base.Destination = "" },
		func(in *Input) { in.Base.Root = hash("other") },
		func(in *Input) { in.Base.Ref = "refs/heads/not.lock" },
		func(in *Input) { in.Base.Policy = in.Base.Record },
		func(in *Input) { in.Base.Revision = 2 },
		func(in *Input) { in.Base.Sequence = 1<<63 - 1 },
		func(in *Input) { in.Review.Directory = "" },
		func(in *Input) { in.Review.Epochs = nil },
		func(in *Input) { in.Review.Parent.Tip = hash("changed")[:40] },
		func(in *Input) { in.Review.Parent.Commit = hash("changed") },
		func(in *Input) { in.Review.Parent.Record = hash("changed") },
		func(in *Input) { in.Review.Parent.Destination = hash("changed") },
		func(in *Input) { in.Review.Scope = "" },
		func(in *Input) { in.Active.Channel = hash("other")[:32] },
		func(in *Input) { in.Active.Recipient = "other" },
		func(in *Input) { in.Limits.Records = 1 },
	} {
		in := preflight()
		mutate(&in)
		if e, p, err := Build(ctx, in); p != nil || e.Record != nil || err != ErrInvalid && err != ErrLimit {
			t.Fatal("bad preflight")
		}
	}
	if got, err := new(Pending).Prepare(ctx, Release{}); err != ErrCapability || got != nil {
		t.Fatal("zero preparation")
	}
	if got, err := new(Prepared).Deliver(ctx, nil, nil); err != ErrCapability || got.Record != nil {
		t.Fatal("zero handoff")
	}
	if strings.Contains(fmt.Sprintf("%+v %#v %v", preflight(), preflight().Review, Delivery{Intent: Intent{Review: preflight().Review}}), base().Tip) {
		t.Fatal("private evidence in diagnostics")
	}
}

func replacements() Input {
	in := preflight()
	in.Review.Epochs = append(in.Review.Epochs, hash("next"))
	for _, label := range []string{"first", "second", "third"} {
		a := in.Review.Parent
		a.Sequence++
		a.Record, a.Commit, a.Target = hash(label+" record"), hash(label+" commit"), hash(label+" target")
		a.Deadline = 95 // Abandoned deadline does not expire its successor.
		in.Superseded = append(in.Superseded, Abandoned{
			Parent: in.Review.Parent, Authorization: a, Closure: hash(label + " closure"),
			OnAbandon: []access.Retirement{{Role: access.EpochKey, Epoch: 2, Fingerprint: hash(label + " key")}},
		})
		in.Review.Parent = a
	}
	return in
}

func TestAllSupersededTargetsAndKeys(t *testing.T) {
	in := replacements()
	prior, err := validate(in)
	if err != nil || len(prior.targets) != 3 || len(prior.retired) != 3 {
		t.Fatal("lost prior attempts")
	}
	// Force a deterministic nonadjacent target collision before any signer.
	s := staging{directory: []byte("abc"), keys: []byte("xyz")}
	target, err := wire.PolicyTarget(s.directory, s.keys)
	if err != nil {
		t.Fatal(err)
	}
	in.Superseded[0].Authorization.Target = target
	in.Superseded[1].Parent = in.Superseded[0].Authorization
	prior, err = validate(in)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.authorize(t.Context(), 200, in.Limits, prior.targets, in.SignAuthorization); err != ErrInvalid || got.Record != nil {
		t.Fatal("nonadjacent target reused")
	}
	for name, change := range map[string]func(*Input){
		"gap":            func(i *Input) { i.Superseded = i.Superseded[1:] },
		"missing suffix": func(i *Input) { i.Superseded = i.Superseded[:2] },
		"duplicate target": func(i *Input) {
			i.Superseded[2].Authorization.Target = i.Superseded[0].Authorization.Target
			i.Review.Parent = i.Superseded[2].Authorization
		},
		"closure":          func(i *Input) { i.Superseded[0].Closure = "" },
		"inventory":        func(i *Input) { i.Superseded[1].OnAbandon = nil },
		"epoch reuse":      func(i *Input) { i.Review.Epochs[1] = i.Superseded[0].OnAbandon[0].Fingerprint },
		"missing rotation": func(i *Input) { i.Review.Epochs = i.Review.Epochs[:1] },
		"changed binding":  func(i *Input) { i.Superseded[1].Authorization.Ref = "refs/heads/changed" },
		"changed tip":      func(i *Input) { i.Superseded[0].Authorization.Tip = hash("other")[:40] },
		"changed parent":   func(i *Input) { i.Superseded[1].Parent.Commit = hash("other") },
	} {
		t.Run(name, func(t *testing.T) {
			bad := replacements()
			change(&bad)
			if _, err := validate(bad); err != ErrInvalid {
				t.Fatal("accepted invalid replacement")
			}
		})
	}
}

func TestConfirmBeforeSigning(t *testing.T) {
	for name, change := range map[string]func(*Comparison){
		"destination":      func(c *Comparison) { c.Head.Destination = hash("other") },
		"commit":           func(c *Comparison) { c.Head.Commit = hash("other") },
		"record":           func(c *Comparison) { c.Head.Record = hash("other") },
		"target":           func(c *Comparison) { c.Head.Target = hash("other") },
		"deadline":         func(c *Comparison) { c.Head.Deadline++ },
		"attempt":          func(c *Comparison) { c.Attempt = hash("other")[:32] },
		"scope":            func(c *Comparison) { c.Scope = hash("other") },
		"missing evidence": func(c *Comparison) { c.Digest = "" },
		"future":           func(c *Comparison) { c.Observed++ },
		"before staging":   func(c *Comparison) { c.Observed-- },
		"expired":          func(c *Comparison) { c.ValidUntil = 100 },
	} {
		t.Run(name, func(t *testing.T) {
			s := &staging{clock: window{floor: 100, until: 200, now: func(context.Context) (int64, error) { return 100, nil }}}
			s.intent.Authorization = replacements().Review.Parent
			s.intent.Authorization.Deadline = 200
			p := Pending{stage: s}
			r := Release{Mandate: mandate("release"), SignPolicy: preflight().SignAuthorization,
				Confirm: func(_ context.Context, i Intent, m Mandate) (Comparison, error) {
					proof := Comparison{Mandate: m, Head: i.Authorization, Observed: 100, ValidUntil: 120, Digest: hash("proof")}
					change(&proof)
					return proof, nil
				},
			}
			if out, err := p.Prepare(t.Context(), r); out != nil || err != ErrDenied {
				t.Fatal("invalid confirmation")
			}
			if out, err := p.Prepare(t.Context(), r); out != nil || err != ErrSpent {
				t.Fatal("denial did not spend authority")
			}
		})
	}
}

func TestRetiredTargetStillBlockedAfterActivation(t *testing.T) {
	in := preflight()
	in.Base.Revision = 2
	in.Base.Epoch = 2
	in.Base.Sequence = 6
	in.Base.Record = in.Base.Policy
	in.Active.Revision = 2
	in.Active.Epoch = 2
	in.Review.Epochs = []string{hash("initial epoch"), hash(in.Active.Recipient)}
	in.Review.Parent = in.Base
	in.RetiredTargets = []string{hash("superseded")}
	prior, err := validate(in)
	if err != nil || !prior.targets[in.RetiredTargets[0]] {
		t.Fatal("lost target after activation or forced unnecessary rotation")
	}
	in.RetiredTargets = nil
	if _, err := validate(in); err != ErrInvalid {
		t.Fatal("missing retirement snapshot")
	}
}

func TestChangeRequiresRotationAndRestrictedCustody(t *testing.T) {
	in := preflight()
	in.Active.Members = []access.Member{{Recipient: "member", Role: access.Reader}}
	for _, test := range []string{"removal", "handover", "missing verifier", "abandoned reader", "abandoned writer"} {
		t.Run(test, func(t *testing.T) {
			h, err := validate(in)
			if err != nil {
				t.Fatal(err)
			}
			i := Intent{Review: in.Review}
			d := in.Active
			d.Revision++
			switch test {
			case "removal":
				d.Members = nil
			case "handover", "missing verifier":
				d.Members = nil
				d.Recovery = "incoming"
				d.Epoch++
				d.Recipient = "new"
				i.Epochs = append(i.Epochs, hash(d.Recipient))
				i.OnAbandon = []access.Retirement{
					{Role: access.EpochKey, Epoch: 2, Fingerprint: hash(d.Recipient)},
					{Role: access.RecoveryKey, Epoch: 2, Fingerprint: hash(d.Recovery)},
				}
				if test == "handover" {
					i.Verifier = hash(d.Recovery)
				} else {
					i.Recovery = true
				}
			case "abandoned reader":
				h.retired[hash("applicant")] = true
				d.Members = append(d.Members, access.Member{Recipient: "applicant", Role: access.Reader})
				i.OnAbandon = []access.Retirement{{Role: access.MemberKey, Epoch: 1, Fingerprint: hash("applicant")}}
			case "abandoned writer":
				fp := hash(strings.Repeat("a", 32))
				h.retired[fp] = true
				d.Members = []access.Member{{Recipient: "member", Role: access.Writer, WriterKey: strings.Repeat("61", 32)}}
				i.OnAbandon = []access.Retirement{{Role: access.WriterKey, Epoch: 1, Fingerprint: fp}}
			}
			if err := i.checkChange(d, h); err == nil {
				t.Fatal("unsafe change accepted")
			}
		})
	}
}
