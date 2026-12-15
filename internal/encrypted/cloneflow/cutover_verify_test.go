//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/install"
)

// The independent operator expects a fully specified private audit, not
// merely a nonempty digest in a well-signed receipt.
func cutoverResult(s cutoverState) evidence.Result {
	return evidence.Result{Outcome: "verified", Actual: s.Seed.Head,
		Audit: membershipDigest("cutover restored", s.Plan.Scope, s.Source.History, s.Seed.Audit, s.Seed.Roster, s.Seed.Span)}
}

func cutoverOrder(s cutoverState, m message) bool {
	p, seed := s.Plan, s.Seed
	return p == m.plan && bytes.Equal(s.Request, m.raw) && p.Purpose == evidence.Instruction &&
		p.Verification == (evidence.Verification{Phase: "creation", Authorization: seed.A1, PolicyExpires: seed.PolicyExpires}) &&
		p.Subject == seed.Head && seed.Head.Tip == s.Source.Tip && seed.Span.Tip == s.Source.Tip && seed.Span.Base == "" &&
		p.Scope == membershipDigest("cutover final", s.Source, seed) && time.Now().Unix() < p.Expires
}

// Re-authenticate the retained instruction and reply on every open. The
// private exchange peers retain their keys and nonce stores in memory.
func cutoverReceipt(ctx context.Context, s cutoverState, m message, reply []byte) error {
	if !cutoverOrder(s, m) || len(reply) <= ed25519.SignatureSize {
		return ErrTrust
	}
	held, err := m.to.Receive(ctx, s.Plan, s.Request, nil)
	if err != nil || !bytes.Equal(held, reply) {
		return ErrTrust
	}
	var packet struct{ Result evidence.Result }
	if json.Unmarshal(held[:len(held)-ed25519.SignatureSize], &packet) != nil || packet.Result != cutoverResult(s) {
		return ErrAudit
	}
	return m.from.Record(ctx, s.Plan, held)
}

func cutoverRecord(ctx context.Context, a cutoverAuthority, m message, reply []byte) error {
	s, err := a.read(ctx)
	if err != nil || s.Phase != cutoverSeeded || cutoverReceipt(ctx, s, m, reply) != nil {
		return ErrTrust
	}
	next := s
	next.Phase, next.Reply = cutoverVerified, reply
	return a.advance(ctx, s, next)
}

type cutoverVerifier struct {
	reader      *Reader
	order       message
	key         Material
	journal     clonejournal.Journal
	result      Result
	destination string
}

// This host receives a restricted instruction only. Ordinary invitations
// and writer grants are unavailable until after the authority changes.
// The source path is a comparison oracle used only after installation.
func cutoverVerify(t *testing.T, authority cutoverAuthority, s cutoverState, order message, cfg Config,
	key Material, baseline adminjournal.State, oracle string) cutoverVerifier {
	t.Helper()
	ctx, seed := t.Context(), s.Seed
	cfg.Scratch = private(t)
	reader, err := Open(ctx, cfg)
	must(t, err)
	dest := filepath.Join(private(t), "verification")
	id, err := checkout.DestinationID(dest)
	must(t, err)
	pin := clonejournal.Pin{Binding: cfg.Binding, Minimum: seed.Head, Branch: "refs/heads/verify",
		Checkout: id, Approval: hash(s.Request), Grant: key.Grant}
	j := journal(t, pin)
	v := cutoverVerifier{reader: reader, order: order, key: key, journal: j, destination: dest}
	verify := func(ctx context.Context, p evidence.Plan) (evidence.Result, error) {
		request, prior, err := order.to.Store.Load(ctx, p.ID)
		if err != nil || prior != nil || !bytes.Equal(request, s.Request) || p != s.Plan || !cutoverOrder(s, order) ||
			cfg.Identity != seed.Physical || key.Grant != (evidence.Grant{Recipient: seed.Verifier, Access: "reader"}) {
			return evidence.Result{}, ErrTrust
		}
		state, err := j.Create(ctx, func(ctx context.Context, got clonejournal.Pin) error {
			if got != pin || got.Approval != hash(request) || got.Minimum != p.Subject || got.Binding != p.Subject.Binding {
				return ErrTrust
			}
			return ctx.Err()
		})
		must(t, err)
		wrong := key
		wrong.Identity, _, err = reader.age.Generate(ctx)
		must(t, err)
		defer clear(wrong.Identity)
		if _, denied, e := reader.Receive(ctx, j, state.Generation, wrong, nil); e == nil || denied != (Result{}) {
			t.Fatal("unenrolled verifier restored data")
		}
		state, err = j.Read(ctx)
		must(t, err)
		if !state.RefreshRequired || state.Observed.At != 0 || state.Installation.Attempt != "" {
			t.Fatal("denial produced an observation or installation")
		}
		var trail *auditTrail
		state, got, err := reader.receive(ctx, j, state.Generation, key, nil, &trail)
		must(t, err)
		if !exactObservation(state, got) || got.Checkpoint != seed.Head || got.Digest != seed.Audit ||
			got.Expires != seed.PolicyExpires || got.Data == nil || got.Data.OperationID() != seed.Operation ||
			!seed.covers(s.Source, got.Data.Range()) || trail == nil || len(trail.entries) != 3 || len(trail.positions) != 3 ||
			trail.positions[0].head != seed.A1 || trail.positions[2].head != seed.Head {
			return evidence.Result{}, ErrAudit
		}
		membershipCannotOpen(t, reader, ageprovider.Keyring, 4, wrong.Identity, trail.entries[1].Payloads["keys.age"])
		// Reopen P1 from the receiver's own authenticated bytes and check
		// the exact approved directory, recovery owner and writer keys.
		codec, err := reader.profile.Codec(reader.age)
		must(t, err)
		lab := membershipLab{f: &fixture{publisher: reader, author: key}, state: baseline, line: trail.entries}
		lab.genesis.release.Result = seed.Head
		var epochs [][]byte
		defer func() {
			for _, k := range epochs {
				clear(k)
			}
		}()
		_, directory := lab.membershipHistory(t, codec, &epochs)
		if len(epochs) != 1 || membershipDigest("cutover policy", membershipPolicy(t, directory, baseline.Active.Epochs)) != seed.Roster {
			return evidence.Result{}, ErrTrust
		}
		app := install.Approval{Pin: pin, Observed: state.Observed, Destination: dest, Attempt: nonce(),
			Operation: seed.Operation, Range: got.Data.Range(), Expires: p.Expires}
		done, err := install.Install(ctx, j, state.Generation, got.Data, app, func(ctx context.Context) (install.Approval, error) {
			current, err := authority.read(ctx)
			if err != nil || current.Phase != cutoverSeeded || !cutoverOrder(current, order) || current.Seed != seed {
				return install.Approval{}, ErrTrust
			}
			return app, reader.Recheck(ctx, got, key, time.Now().Unix())
		})
		must(t, err)
		if done.Installation.CompletedAt == 0 || done.Installation.Head != seed.Head ||
			cutoverHistory(t, dest, seed.Head.Tip) != s.Source.History {
			return evidence.Result{}, ErrAudit
		}
		compareCheckouts(t, oracle, dest)
		v.result = got
		return cutoverResult(s), nil
	}

	// Lose the response after the independent verifier durably installed
	// the checkout. Recover only the same signed reply, never repeat work.
	reply, err := order.to.Receive(ctx, s.Plan, s.Request, verify)
	must(t, err)
	original := hash(reply)
	reply = nil
	authority.check(t, cutoverSeeded, s.Source, seed.Head.Destination, seed.Writers)
	if _, accepted, err := order.from.Store.Load(ctx, s.Plan.ID); err != nil || accepted != nil {
		t.Fatal("lost response treated as accepted")
	}
	reply, err = order.to.Receive(ctx, s.Plan, s.Request, func(context.Context, evidence.Plan) (evidence.Result, error) {
		t.Fatal("verification repeated after response loss")
		return evidence.Result{}, ErrTrust
	})
	must(t, err)
	if hash(reply) != original || original == seed.CreationReceipt {
		t.Fatal("wrong final receipt")
	}
	bad := bytes.Clone(reply)
	bad[len(bad)-1] ^= 1
	if cutoverRecord(ctx, authority, order, bad) == nil {
		t.Fatal("altered receipt accepted")
	}
	must(t, cutoverRecord(ctx, authority, order, reply))
	return v
}

// A fresh signed comparison against the verifier's own retained installation
// is required even with a valid historical receipt. This CAS is the only
// ownership change. It retires old jobs and permissions before any new grant.
func (v cutoverVerifier) switchAuthority(t *testing.T, a cutoverAuthority, src *cutoverSource, report cutoverInventory) error {
	t.Helper()
	ctx := t.Context()
	s, err := a.read(ctx)
	if err != nil || s.Phase != cutoverVerified || s.Source != report || !src.intact(t, report) ||
		cutoverReceipt(ctx, s, v.order, s.Reply) != nil || v.result.Checkpoint != s.Seed.Head ||
		!s.Seed.covers(report, v.result.Data.Range()) {
		return ErrTrust
	}
	comparison := issue(t, v.reader.profile, evidence.Plan{Purpose: evidence.Comparison, Operation: s.Plan.Operation,
		Subject: s.Seed.Head, Scope: membershipDigest("cutover switch", s.Plan.Scope, hash(s.Reply)), Expires: s.Plan.Expires},
		"operator", "observer")
	proof, err := comparison.exchange(ctx, func(ctx context.Context, p evidence.Plan) (evidence.Result, error) {
		stored, err := v.journal.Read(ctx)
		i := stored.Installation
		if err != nil || !exactObservation(stored, v.result) || i.Head != p.Subject || i.CompletedAt == 0 ||
			i.Stage.Operation != s.Seed.Operation || v.journal.Pin.Approval != hash(s.Request) ||
			v.reader.Recheck(ctx, v.result, v.key, time.Now().Unix()) != nil {
			return evidence.Result{}, ErrTrust
		}
		receipt := checkout.Receipt{Name: i.Stage.ReceiptName, Digest: i.Stage.ReceiptDigest}
		if err := checkout.VerifyInstalled(ctx, v.destination, v.journal.Pin.Branch, v.result.Data.Range(), receipt); err != nil {
			return evidence.Result{}, err
		}
		return evidence.Result{Outcome: "equal", Floor: i.Head, Actual: i.Head, Observed: time.Now().Unix()}, nil
	})
	if err != nil || proof == "" || !src.intact(t, report) || v.reader.CheckHead(ctx, s.Seed.Head) != nil || time.Now().Unix() >= s.Plan.Expires {
		return ErrTrust
	}
	next := s
	next.Phase, next.Comparison = cutoverSwitched, proof
	return a.advance(ctx, s, next)
}
