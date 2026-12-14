//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/genesis"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// Before delivery the exact A1 is compared on a separately opened client.
// The observer holds a separately provisioned binding and signed private
// request. No invitation or membership follows from this comparison.
func compareAuthorization(ctx context.Context, t *testing.T, observer *Reader, attempt, scope string, deadline int64, c clonejournal.Creation) (clonejournal.Comparison, error) {
	t.Helper()
	plan := evidence.Plan{Purpose: evidence.Comparison, Subject: c.Authorization, Operation: attempt, Scope: scope, Expires: deadline}
	msg := issue(t, observer.profile, plan, "operator", "observer")
	var observed int64
	digest, err := msg.exchange(ctx, func(ctx context.Context, p evidence.Plan) (evidence.Result, error) {
		if err := observer.CheckAuthorization(ctx, p.Subject, time.Now().Unix()); err != nil {
			return evidence.Result{}, err
		}
		observed = time.Now().Unix()
		return evidence.Result{Outcome: "creation", Actual: p.Subject, Observed: observed}, nil
	})
	if err != nil {
		return clonejournal.Comparison{}, err
	}
	return clonejournal.Comparison{Attempt: attempt, Digest: digest, Head: c.Authorization, Observed: observed, Expires: deadline}, nil
}

// The outgoing verifier is purely observational. It cannot emit restrictions
// or advance the controller state. Only the exact prepared pair is allowed.
func (f *fixture) publisherClient(t *testing.T, c clonejournal.Creation, release *clonejournal.Release, writerFingerprint string) outergit.Client {
	t.Helper()
	r := f.publisher
	tx, err := localbare.Open(t.Context(), r.bare, r.dst, r.identity)
	must(t, err)
	return outergit.Client{Binding: r.dst, Transport: tx, Verify: func(ctx context.Context, b outergit.Binding, line []outergit.Entry) error {
		if b != r.dst || len(line) != 1 && len(line) != 3 || line[0].ID != c.Authorization.Commit {
			return ErrTrust
		}
		if len(line) == 3 && (line[1].ID != release.PolicyCommit || line[2].ID != release.Result.Commit) {
			return ErrTrust
		}
		admin, err := r.profile.VerifyAdmin(ctx, r.wirePin(), limits(), line)
		if err != nil {
			return err
		}
		// Trust for this one synthetic genesis comes from the approved proposal.
		// The full independent receipt path reopens the authenticated directories.
		roster := map[string][]wire.Writer{}
		parent, previous := "", ""
		if len(line) == 3 {
			parent, previous = c.Authorization.Commit, c.Authorization.Record
			roster[release.Result.Policy] = []wire.Writer{{Member: writerFingerprint, Key: f.writer.Public().(ed25519.PublicKey)}}
		}
		signed, err := admin.VerifyWriters(ctx, roster)
		if err != nil {
			return err
		}
		head := signed.Head()
		if len(line) == 1 && head.ID != c.Authorization.Record || len(line) == 3 && head.ID != release.Result.Record {
			return ErrTrust
		}
		return signed.CheckDispatch(wire.Dispatch{Create: len(line) == 1, Parent: parent, Previous: previous, Now: func() (time.Time, error) { return time.Now(), ctx.Err() }})
	}}
}

type publication struct {
	creation       clonejournal.Creation
	release        clonejournal.Release
	epoch, receipt string
	entries        [3]outergit.Entry
}

func (f *fixture) create(t *testing.T) (evidence.Checkpoint, string) {
	p := f.publish(t)
	return p.release.Result, p.receipt
}

func (f *fixture) publish(t *testing.T) publication {
	t.Helper()
	ctx := t.Context()
	r := f.publisher
	approval, ring, epoch, proofs := r.approve(t, f.writer, f.member.Identity, f.expires)
	defer ring.Destroy()
	tip := f.export.Range().Tip.String()
	scope := f.scope(proofs)
	sign := &mandate{f: f, scope: scope, proofs: proofs}
	sender, state := f.createJournal(t, scope)
	pending, err := genesis.Build(ctx, genesis.Input{
		Binding: r.binding, Profile: r.profile, Age: r.age, Bundle: r.data, Limits: limits(),
		Approval: approval, Ring: ring, Source: f.export, Epoch: epoch, Administrator: f.cfg.Root,
		Writer: f.writer.Public().(ed25519.PublicKey), Attempt: nonce(), Scope: scope, Deadline: f.expires - 60, Expires: f.expires - 30,
		Now: now, SignAuthorization: sign.signer(wire.Authorize),
	})
	must(t, err)
	a, creation := pending.Authorization()
	if len(a.Payloads) != 0 || a.Kind != outergit.Authorize || creation.Tip != tip || creation.Operation == "" {
		t.Fatal("invalid A1")
	}
	var release clonejournal.Release
	if !sign.approved(creation) || sign.authorization != creation.Authorization.Record {
		t.Fatal("A1 differs from local decision")
	}
	pub := f.publisherClient(t, creation, &release, proofs.writer)
	sent, err := pub.Create(ctx, a, func(ctx context.Context, u outergit.Update) error {
		if u.Binding != r.dst || u.Expected != "" || u.Kind != outergit.Authorize || u.Tip != creation.Authorization.Commit || u.Intermediate != "" {
			return ErrTrust
		}
		var e error
		state, e = sender.PrepareCreation(ctx, state.Generation, creation)
		return e
	})
	must(t, err)
	if !sent.ExactReadback || sent.PairAttempted() || !sent.Local.Closed {
		t.Fatal("unexpected A1 outcome")
	}
	state, ack, err := r.Receive(ctx, sender, state.Generation, Material{}, nil)
	must(t, err)
	if ack.Checkpoint != creation.Authorization || ack.Data != nil || state.Observed.At != 0 || state.AuthorizedAt == 0 || state.ExposedAt != 0 || len(state.Holds) != 1 {
		t.Fatal("pending authorization claimed data or lost its hold")
	}
	if _, err := sender.BeginInstall(ctx, state.Generation, nonce()); err == nil {
		t.Fatal("pending A1 authorized installation")
	}
	state, err = sender.Read(ctx)
	must(t, err)

	// Exact-state comparison first, then a second one at the exposure gate.
	observerCfg := f.cfg
	observerCfg.Scratch = private(t)
	observer, err := Open(ctx, observerCfg)
	must(t, err)
	attempt := nonce()
	releaseScope := hash([]byte(scope + attempt + creation.Authorization.Target))
	confirm := func(ctx context.Context, c clonejournal.Creation) (clonejournal.Comparison, error) {
		if ctx.Err() != nil || !reflect.DeepEqual(c, creation) || !sign.approved(c) {
			return clonejournal.Comparison{}, ErrTrust
		}
		checkClean(t, f.origin, tip)
		comparison, err := compareAuthorization(ctx, t, observer, attempt, releaseScope, f.expires-120, c)
		if err == nil && comparison.Attempt == attempt && comparison.Head == creation.Authorization {
			sign.confirmed = creation.Authorization
		}
		return comparison, err
	}
	pair, err := pending.Prepare(ctx, genesis.Release{Attempt: attempt, Scope: releaseScope, Expires: f.expires - 120, Confirm: confirm,
		SignPolicy: sign.signer(wire.Policy), SignData: sign.signer(wire.Data)})
	must(t, err)
	release = pair.Metadata()
	if release.Result.Policy != sign.policy || release.Result.Record != sign.data || release.Result.Tip != tip || release.Result.Binding != f.cfg.Binding || release.PolicyExpires != f.expires {
		t.Fatal("unexpected initial pair")
	}
	instruction := issue(t, r.profile, evidence.Plan{
		Purpose: evidence.Instruction, Operation: attempt, Scope: releaseScope, Subject: release.Result, Expires: f.expires - 130,
		Verification: evidence.Verification{Phase: "creation", Authorization: creation.Authorization, PolicyExpires: release.PolicyExpires},
	}, "administrator", "verifier")
	release.Instruction = hash(instruction.raw)
	state, err = sender.PrepareRelease(ctx, state.Generation, release)
	must(t, err)
	checkClean(t, f.origin, tip)
	envs, err := pair.Deliver(ctx, func(ctx context.Context, c clonejournal.Creation, proposal clonejournal.Release) (clonejournal.State, error) {
		proposal.Instruction = hash(instruction.raw)
		if proposal != release || !reflect.DeepEqual(c, creation) || instruction.plan.Subject != release.Result || instruction.plan.Operation != release.Attempt || time.Now().Unix() >= instruction.plan.Expires {
			return clonejournal.State{}, ErrTrust
		}
		return sender.Expose(ctx, state.Generation, func(ctx context.Context, pin clonejournal.Pin, bound clonejournal.Creation, actual clonejournal.Release) (clonejournal.Comparison, error) {
			if pin != sender.Pin || actual != release {
				return clonejournal.Comparison{}, ErrTrust
			}
			return confirm(ctx, bound)
		})
	})
	must(t, err)
	state, err = sender.Read(ctx)
	must(t, err)
	if state.ExposedAt == 0 || state.Observed.At != 0 || state.Release != release {
		t.Fatal("missing durable exposure before transfer")
	}
	post, err := pub.Advance(ctx, creation.Authorization.Commit, func(ctx context.Context, u outergit.Update) error {
		if u.Binding != r.dst || u.Kind != outergit.Policy || u.Expected != creation.Authorization.Commit || u.Intermediate != release.PolicyCommit || u.Tip != release.Result.Commit {
			return ErrTrust
		}
		current, err := sender.Read(ctx)
		if err != nil || current.Generation != state.Generation || current.ExposedAt == 0 || current.Release != release || current.Exposure.Expires <= time.Now().Unix() || !sign.approved(current.Creation) || time.Now().Unix() >= instruction.plan.Expires {
			return ErrTrust
		}
		return r.CheckHead(ctx, creation.Authorization)
	}, envs[0], envs[1])
	must(t, err)
	if !post.PairAttempted() || !post.ExactReadback || !post.Local.Closed {
		t.Fatal("unconfirmed P1/D1")
	}
	confirmReceipt := func(ctx context.Context, head evidence.Checkpoint, audit string) (string, error) {
		if head != release.Result || audit == "" {
			return "", ErrTrust
		}
		return instruction.exchange(ctx, func(ctx context.Context, p evidence.Plan) (evidence.Result, error) {
			if p.Subject != head || p.Verification.Authorization != creation.Authorization {
				return evidence.Result{}, ErrTrust
			}
			// The incoming verifier is restricted to this initial pair.
			tx, e := localbare.Open(ctx, observer.bare, observer.dst, observer.identity)
			if e != nil {
				return evidence.Result{}, e
			}
			client := outergit.Client{Binding: observer.dst, Transport: tx, Verify: func(ctx context.Context, b outergit.Binding, entries []outergit.Entry) error {
				if b != observer.dst || len(entries) != 3 || entries[0].ID != p.Verification.Authorization.Commit {
					return ErrTrust
				}
				checked, e := observer.audit(ctx, entries, wire.RestrictiveFloor{Creation: true}, f.member, time.Now().Unix())
				if e != nil || checked.result.Checkpoint != p.Subject || checked.result.Digest != audit ||
					checked.result.Data == nil || checked.result.Data.OperationID() != creation.Operation ||
					checked.result.Data.Range() != f.export.Range() {
					return ErrAudit
				}
				return nil
			}}
			oid, e := client.Observe(ctx, head.Commit)
			if e != nil || oid != head.Commit {
				return evidence.Result{}, ErrAudit
			}
			return evidence.Result{Outcome: "verified", Actual: head, Audit: audit}, nil
		})
	}
	// A failed independent receipt must retain both signed restrictions.
	// Recovery re-reads the exact pair, without dispatching it again.
	interrupted := false
	_, missing, err := r.Receive(ctx, sender, state.Generation, f.member, func(context.Context, evidence.Checkpoint, string) (string, error) {
		interrupted = true
		return "", ErrTrust
	})
	if !interrupted || err == nil || missing != (Result{}) {
		t.Fatal("failed receipt returned data or did not reach independent verifier")
	}
	state, err = sender.Read(ctx)
	must(t, err)
	if !state.RefreshRequired || state.Observed.At != 0 || state.Receipt != "" || state.ExposedAt == 0 || len(state.Holds) != 2 || !state.Holds[1].PreventiveOnly {
		t.Fatal("unconfirmed read lost exposure or a hold")
	}
	state, confirmed, err := r.Receive(ctx, sender, state.Generation, f.member, confirmReceipt)
	must(t, err)
	if state.ExposedAt == 0 || state.Receipt == "" || len(state.Holds) != 0 || state.Observed.Head != release.Result || confirmed.Data == nil {
		t.Fatal("activation receipt or exact observation missing")
	}
	return publication{creation: creation, release: release, receipt: state.Receipt, epoch: epoch, entries: [3]outergit.Entry{
		{ID: creation.Authorization.Commit, Envelope: a},
		{ID: release.PolicyCommit, Parent: creation.Authorization.Commit, Envelope: envs[0]},
		{ID: release.Result.Commit, Parent: release.PolicyCommit, Envelope: envs[1]},
	}}
}

// mandate is an isolated, single-use test signer. Genesis is the trusted
// local encoder of the random ciphertext commitments. The host approves
// those bytes here, then checks the exact record IDs before each handoff.
type mandate struct {
	f                                   *fixture
	proofs                              clearance
	scope                               string
	confirmed                           evidence.Checkpoint
	authorization, target, policy, data string
}

func (f *fixture) scope(p clearance) string {
	b := f.cfg.Binding
	span := f.export.Range()
	return hash([]byte(fmt.Sprintf("e4-create %s %s %s %s %s %s %s %s %s %d %d %s %s %s %s %s %d",
		b.Channel, b.Ref, b.Root, b.Destination, b.Outer, b.Inner, hash(f.writer.Public().(ed25519.PublicKey)), span.Tip.String(), span.Digest, span.Length,
		f.expires, p.writer, p.verifier, p.custodian, p.epoch, p.proofs, p.expires)))
}
func (m *mandate) current() bool {
	f := m.f
	return f.cfg.Binding == f.publisher.binding && f.cfg.Binding.Root == hash(f.admin.Public().(ed25519.PublicKey)) &&
		m.proofs.verifier == f.member.Grant.Recipient && f.member.Grant.Access == "reader" && m.proofs.proofs != "" &&
		m.scope == f.scope(m.proofs) && time.Now().Unix() < min(m.proofs.expires, f.expires-130)
}

func (m *mandate) approved(c clonejournal.Creation) bool {
	p := m.proofs
	want := []string{p.writer, p.verifier, p.custodian}
	slices.Sort(want)
	return m.current() && c.Scope == m.scope && c.Tip == m.f.export.Range().Tip.String() && c.EpochFingerprint == p.epoch &&
		slices.Equal(want, c.Recipients) && c.Authorization.Binding == m.f.cfg.Binding && c.Authorization.Target == m.target &&
		c.Authorization.Record == m.authorization && c.Authorization.Deadline == m.f.expires-60 && c.Expires == m.f.expires-30
}

func (m *mandate) signer(kind string) wire.RecordSigner {
	return func(ctx context.Context, got string, raw []byte) ([]byte, error) {
		rec, err := wire.ParseRecord(raw)
		if err != nil || ctx.Err() != nil || kind != got || rec.Kind != kind || !m.current() {
			return nil, ErrTrust
		}
		want := wire.Record{Binding: m.f.publisher.wirePin(), Kind: kind}
		var slot *string
		key := m.f.admin
		switch kind {
		case wire.Authorize:
			want.Sequence, want.Target, want.Deadline = 1, rec.Target, m.f.expires-60
			slot = &m.authorization
		case wire.Policy:
			if m.confirmed.Record == "" || m.confirmed.Record != m.authorization || m.confirmed.Target != m.target || len(rec.Files) != 2 {
				return nil, ErrTrust
			}
			var fileLines bytes.Buffer
			for _, file := range rec.Files {
				fmt.Fprintf(&fileLines, "file %s %d %s\n", file.Path, file.Size, file.SHA256)
			}
			if hash(fileLines.Bytes()) != m.target {
				return nil, ErrTrust
			}
			want.Sequence, want.Revision, want.Epoch = 2, 1, 1
			want.Previous, want.Parent, want.Files = m.confirmed.Record, m.confirmed.Commit, rec.Files
			slot = &m.policy
		case wire.Data:
			if m.policy == "" || m.confirmed.Record == "" || rec.Parent == m.confirmed.Commit {
				return nil, ErrTrust
			}
			want.Sequence, want.Revision, want.Epoch = 3, 1, 1
			want.Previous, want.Policy, want.Parent, want.Files = m.policy, m.policy, rec.Parent, rec.Files
			key = m.f.writer
			slot = &m.data
		default:
			return nil, ErrTrust
		}
		exact, err := want.MarshalText()
		if err != nil || !bytes.Equal(raw, exact) || *slot != "" {
			return nil, ErrTrust
		}
		sig := ed25519.Sign(key, exact)
		id, err := wire.RecordID(exact, sig)
		if err != nil {
			return nil, ErrTrust
		}
		if kind == wire.Authorize {
			m.target = rec.Target
		}
		*slot = id
		return sig, nil
	}
}
