//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"reflect"
	"slices"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/policychange"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// One private administrator decision, separate from inspection. The old
// controller sees a public application and proof, never the incoming key.
type custodyReplacement struct {
	base                         evidence.Checkpoint
	audit, comparison, recipient string
	admin                        ed25519.PrivateKey
	proof                        access.Evidence
	store                        challenges
	authorization                outergit.Entry
	pending                      *policychange.Pending
}

func custodyProof(t *testing.T, r *Reader, base evidence.Checkpoint, at int64, recipient string, identity []byte, store challenges) access.Evidence {
	t.Helper()
	ctx := t.Context()
	codec, err := r.profile.Codec(r.age)
	must(t, err)
	e := access.Enrollment{PolicyID: base.Policy, Request: access.Request{Channel: base.Channel,
		Member: access.Member{Role: access.Recovery, Recipient: recipient}}}
	challenge, err := codec.Issue(ctx, e, at, at+300, store, func(ctx context.Context, to string, raw []byte) ([]byte, error) {
		if to != recipient {
			return nil, ErrTrust
		}
		return r.age.Encrypt(ctx, ageprovider.SingleControl, []string{to}, source(raw))
	})
	must(t, err)
	body, err := r.age.Decrypt(ctx, ageprovider.SingleControl, 1, identity, source(challenge))
	must(t, err)
	defer clear(body)
	response, err := codec.Respond(ctx, e, body, at, nil)
	must(t, err)
	t.Cleanup(func() { clear(response) })
	return access.Evidence{Request: e.Request, OperatorVerified: true, Response: response}
}

func (c *custodyReplacement) custodyStage(ctx context.Context, r *Reader, order custodyOrder, at int64, digest string,
	history *access.History, active access.Directory, raw []byte) error {
	b := c.base
	if b != order.Base || b.Sequence != 3 || b.Epoch != 1 || digest != c.audit || c.comparison == "" ||
		c.pending != nil || len(c.admin) != ed25519.PrivateKeySize || hash(c.admin.Public().(ed25519.PublicKey)) != b.Root {
		return ErrTrust
	}
	codec, err := r.profile.Codec(r.age)
	if err != nil {
		return ErrTrust
	}
	// ParseRing and the entire audit already authenticated this exact
	// single-epoch fixture. Borrow K1 in place only to construct K1,K2.
	_, tail, ok := bytes.Cut(raw, []byte("\nkey 1 "))
	first, end := bytes.CutSuffix(tail, []byte("\n"))
	if !ok || !end || bytes.Contains(first, []byte("\n")) {
		return ErrAudit
	}
	second, epoch, err := r.age.Generate(ctx)
	if err != nil {
		return ErrTrust
	}
	defer clear(second)
	next := access.Directory{Scope: access.Scope{Channel: b.Channel, Revision: b.Revision + 1, Epoch: b.Epoch + 1},
		Recipient: epoch, Recovery: c.recipient, Expires: at + 600}
	ring, err := codec.NewRing(ctx, next.Scope, [][]byte{first, second})
	if err != nil {
		return ErrAudit
	}
	defer ring.Destroy()
	text, err := codec.EncodeDirectory(ctx, next)
	if err != nil {
		return ErrAudit
	}
	directory := hash(text)
	clear(text)
	parent := access.Parent{PolicyID: b.Policy, RecordID: b.Record, CommitID: b.Commit}
	review := access.Review{Parent: parent, Proposed: next, FullHistoryApproved: true, RecoveryApproved: true,
		Verifier: c.recipient, Evidence: []access.Evidence{c.proof}}
	approved, err := history.Approve(ctx, parent, review, at, c.store)
	if err != nil || len(c.store.pending) != 0 || !slices.Equal(approved.Recipients(), []string{c.recipient}) {
		return ErrTrust
	}
	if _, err := history.Approve(ctx, parent, review, at, c.store); err != access.ErrReview {
		return ErrTrust
	}
	decision := policychange.Review{
		Mandate: policychange.Mandate{Attempt: nonce(), Expires: at + 240,
			Scope: hash([]byte("replace " + digest + c.comparison + directory + hash(c.proof.Response)))},
		Parent: b, Directory: directory, Recovery: true, Verifier: hash([]byte(c.recipient)),
		Epochs: []string{hash([]byte(active.Recipient)), hash([]byte(epoch))},
	}
	deadline := at + 180
	env, pending, err := policychange.Build(ctx, policychange.Input{
		Base: b, Active: active, RetiredTargets: []string{}, Review: decision, Approval: approved, Ring: ring,
		Profile: r.profile, Age: r.age, Administrator: c.admin.Public().(ed25519.PublicKey),
		Limits: wire.Limits{Records: 2, Bytes: 5 << 20}, Deadline: deadline,
		Now: func(ctx context.Context) (int64, error) { return at, ctx.Err() },
		SignAuthorization: func(ctx context.Context, kind string, raw []byte) ([]byte, error) {
			rec, err := wire.ParseRecord(raw)
			if err != nil || kind != wire.Authorize || ctx.Err() != nil {
				return nil, ErrTrust
			}
			// policychange commits the two randomized ciphertexts.
			want := wire.Record{Binding: r.wirePin(), Kind: wire.Authorize, Parent: b.Commit, Previous: b.Record,
				Policy: b.Policy, Revision: b.Revision, Epoch: b.Epoch, Sequence: b.Sequence + 1, Target: rec.Target, Deadline: deadline}
			exact, err := want.MarshalText()
			if err != nil || !bytes.Equal(raw, exact) {
				return nil, ErrTrust
			}
			return ed25519.Sign(c.admin, exact), nil
		},
	})
	if err != nil {
		return err
	}
	i := pending.Intent()
	removed := []string{order.Recipient}
	for _, m := range active.Members {
		removed = append(removed, hash([]byte(m.Recipient)))
	}
	slices.Sort(removed)
	if !reflect.DeepEqual(i.Review, decision) || !slices.Equal(i.Removed, removed) ||
		!slices.Equal(i.Recipients, []string{decision.Verifier}) || len(env.Payloads) != 0 {
		return ErrTrust
	}
	c.authorization = outergit.Entry{ID: i.Authorization.Commit, Parent: b.Commit, Envelope: env}
	c.pending = pending
	return nil
}

// The separate observer holds the original checkpoint independently of the
// candidate. For A it checks the exact one-step extension of that prefix.
func custodyCompare(t *testing.T, r *Reader, line []outergit.Entry, floor, head evidence.Checkpoint, mandate policychange.Mandate, at int64) policychange.Comparison {
	t.Helper()
	return custodyChallenge(t, r, floor, head, mandate, at, func(ctx context.Context) ([]outergit.Entry, error) {
		return line, ctx.Err()
	})
}

func custodyChallenge(t *testing.T, r *Reader, floor, head evidence.Checkpoint, mandate policychange.Mandate, at int64,
	read func(context.Context) ([]outergit.Entry, error)) policychange.Comparison {
	t.Helper()
	ctx := t.Context()
	plan := evidence.Plan{Purpose: evidence.Comparison, ID: nonce(), Subject: head, Operation: mandate.Attempt, Scope: mandate.Scope, Expires: mandate.Expires}
	operator, observer := custodyPeers(t, r.profile, &plan, "operator", "observer", at)
	m := message{from: evidence.Controller{Host: operator, Store: operator}, to: evidence.Controller{Host: observer, Store: observer}, plan: plan}
	var err error
	m.raw, err = m.from.Issue(ctx, plan)
	must(t, err)
	digest, err := m.exchange(ctx, func(ctx context.Context, p evidence.Plan) (evidence.Result, error) {
		if p != plan || floor.Binding != r.binding || head.Binding != r.binding || floor.Sequence < 3 {
			return evidence.Result{}, ErrTrust
		}
		line, err := read(ctx)
		if err != nil || int64(len(line)) != head.Sequence || head.Sequence < floor.Sequence || line[floor.Sequence-1].ID != floor.Commit {
			return evidence.Result{}, ErrTrust
		}
		if _, err := r.profile.VerifyAdmin(ctx, r.wirePin(), limits(), line); err != nil {
			return evidence.Result{}, ErrAudit
		}
		last := line[len(line)-1]
		id, err := wire.RecordID(last.Record, last.Signature)
		if err != nil || head.Commit != last.ID || head.Record != id {
			return evidence.Result{}, ErrChanged
		}
		outcome := "equal"
		if head != floor {
			rec, err := wire.ParseRecord(last.Record)
			want := floor
			want.Sequence++
			want.Commit, want.Record, want.Target, want.Deadline = last.ID, id, rec.Target, rec.Deadline
			if err != nil || rec.Kind != wire.Authorize || rec.Previous != floor.Record || head != want {
				return evidence.Result{}, ErrChanged
			}
			outcome = "extension"
		}
		return evidence.Result{Outcome: outcome, Actual: head, Floor: floor, Observed: at}, nil
	})
	must(t, err)
	return policychange.Comparison{Mandate: mandate, Head: head, Digest: digest, Observed: at, ValidUntil: plan.Expires}
}

func custodyPrepare(t *testing.T, r *Reader, c *custodyReplacement, prefix []outergit.Entry, at int64) *policychange.Prepared {
	t.Helper()
	i := c.pending.Intent()
	release := policychange.Mandate{Attempt: nonce(), Scope: hash([]byte("release " + i.Scope + i.Authorization.Record + i.PolicyDigest)), Expires: at + 120}
	comparison := custodyCompare(t, r, prefix, c.base, i.Authorization, release, at)
	confirmed := false
	prepared, err := c.pending.Prepare(t.Context(), policychange.Release{Mandate: release,
		Confirm: func(ctx context.Context, intent policychange.Intent, m policychange.Mandate) (policychange.Comparison, error) {
			if !reflect.DeepEqual(intent, i) || m != release || confirmed {
				return policychange.Comparison{}, ErrTrust
			}
			confirmed = true
			return comparison, ctx.Err()
		},
		SignPolicy: func(ctx context.Context, kind string, raw []byte) ([]byte, error) {
			if !confirmed || kind != wire.Policy || hash(raw) != i.PolicyDigest || ctx.Err() != nil {
				return nil, ErrTrust
			}
			return ed25519.Sign(c.admin, raw), nil
		},
	})
	must(t, err)
	return prepared
}
