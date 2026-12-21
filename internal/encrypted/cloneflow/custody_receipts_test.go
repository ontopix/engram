//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/labsign"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/policychange"
	"github.com/ontopix/engram/internal/encrypted/receipts"
)

// Distinct evidence keys, also independent of the transport administrator.
// Use E4's strict evidence verifier with a synthetic protected clock.
type custodyHost struct {
	*peer
	at      int64
	order   custodyOrder
	request string
	result  evidence.Result
}

func (h *custodyHost) Now(ctx context.Context) (int64, error) { return h.at, ctx.Err() }

func (h *custodyHost) Sign(ctx context.Context, who evidence.Peer, body []byte) ([]byte, error) {
	if len(h.key) != ed25519.PrivateKeySize || h.at >= h.plan.Expires {
		return nil, ErrTrust
	}
	if h.plan.Purpose == evidence.Instruction {
		var packet struct {
			evidence.Plan
			Issued        int64
			RequestDigest string
			Result        evidence.Result
		}
		want := h.plan
		if who == want.Audience {
			if h.request == "" || h.result.Outcome != "verified" || h.result.Actual != want.Subject || h.result.Audit == "" {
				return nil, ErrTrust
			}
			want.Issuer, want.Audience, want.Purpose = want.Audience, want.Issuer, evidence.Receipt
		}
		if json.Unmarshal(body, &packet) != nil || packet.Plan != want || packet.Issued != h.at ||
			packet.RequestDigest != h.request || packet.Result != h.result {
			return nil, ErrTrust
		}
	}
	return h.peer.Sign(ctx, who, body)
}

func custodyPeers(t *testing.T, profile labsign.Profile, plan *evidence.Plan, from, to string, at int64) (*custodyHost, *custodyHost) {
	t.Helper()
	pins := map[evidence.Peer]ed25519.PublicKey{}
	makeHost := func(role string) *custodyHost {
		pub, priv, err := ed25519.GenerateKey(nil)
		must(t, err)
		t.Cleanup(func() { clear(priv) })
		id := evidence.Peer{Role: role, Fingerprint: hash(pub)}
		pins[id] = pub
		return &custodyHost{peer: &peer{self: id, key: priv, pins: pins, profile: profile}, at: at}
	}
	a, b := makeHost(from), makeHost(to)
	plan.Issuer, plan.Audience = a.self, b.self
	a.plan, b.plan = *plan, *plan
	return a, b
}

// Protected fixture records outside both receipt stores. Retain the
// prospective exposure inventory before issuing the instruction.
type custodyHold struct {
	frozen     bool
	backup     [3]outergit.Entry
	comparison policychange.Comparison
	audit      string
	exposure   policychange.Delivery
}

// Compare the retained, previously audited bytes with the independent
// checkpoint. The ID on the last entry alone cannot prove backup custody.
func (h *custodyHold) custodyIntact(ctx context.Context, base evidence.Checkpoint) bool {
	parent := ""
	for _, entry := range h.backup {
		if _, err := labsign.Commit(ctx, entry); err != nil || entry.Parent != parent {
			return false
		}
		parent = entry.ID
	}
	return parent == base.Commit
}

type custodyHandover struct {
	plan             evidence.Plan
	order            custodyOrder
	issuer, verifier receipts.Journal
}

func custodyJournals(t *testing.T, profile labsign.Profile, h *custodyHold, d policychange.Delivery, at int64) custodyHandover {
	t.Helper()
	i := d.Intent
	p := evidence.Plan{Purpose: evidence.Instruction, ID: nonce(), Operation: d.Comparison.Attempt,
		Subject: d.Policy, Scope: d.Comparison.Scope, Expires: d.Comparison.Expires,
		Verification: evidence.Verification{Phase: "handover", Authorization: i.Authorization, PolicyExpires: i.PolicyExpires}}
	a, b := custodyPeers(t, profile, &p, "administrator", "verifier", at)
	order := custodyOrder{Base: i.Parent, Authorization: i.Authorization, Head: d.Policy, Recipient: i.Verifier,
		Directory: i.Directory, PreviousAudit: h.audit, PolicyExpires: i.PolicyExpires}
	b.order = order
	comparison := h.comparison
	station := func(host *custodyHost) receipts.Journal {
		pin := receipts.Pin{Controller: hash([]byte(nonce())), Local: host.self, Plan: p,
			Authority:   hash([]byte(comparison.Digest + i.Scope + d.Comparison.Digest)),
			Obligations: hash([]byte("frozen " + h.audit + i.PolicyDigest + i.Directory + i.Verifier))}
		j := receipts.Journal{Dir: private(t), Anchor: &witness{}, Pin: pin, Host: host,
			Authenticate: func(ctx context.Context, got receipts.Pin) error {
				if got != pin || !h.frozen || h.audit == "" || h.audit != order.PreviousAudit ||
					!h.custodyIntact(ctx, order.Base) || h.comparison != comparison || comparison.Head != order.Base ||
					comparison.Digest == "" || d.Comparison.Head != i.Authorization || !i.Recovery || !reflect.DeepEqual(h.exposure, d) {
					return ErrTrust
				}
				return ctx.Err()
			}}
		must(t, j.Create(t.Context()))
		return j
	}
	return custodyHandover{plan: p, order: order, issuer: station(a), verifier: station(b)}
}

func custodyOpen(t *testing.T, j receipts.Journal) evidence.Controller {
	t.Helper()
	controller, err := j.Open(t.Context())
	must(t, err)
	return controller
}

// Only the newly reserved session may invoke this callback. It has no
// administrator signing key, prior recipient, inner repository or grant.
func (w custodyHandover) custodyVerify(ctx context.Context, p evidence.Plan, request []byte, r *Reader, line []outergit.Entry, key []byte) (evidence.Result, error) {
	host := w.verifier.Host.(*custodyHost)
	verifier, err := w.verifier.Open(ctx)
	if err != nil {
		return evidence.Result{}, ErrTrust
	}
	stored, reply, err := verifier.Store.Load(ctx, p.ID)
	if err != nil || !bytes.Equal(stored, request) || reply != nil || host.request != "" {
		return evidence.Result{}, ErrTrust
	}
	permit := func(ctx context.Context, order custodyOrder) (int64, error) {
		if p != host.plan || order != host.order || p.Subject != order.Head || p.Verification.Authorization != order.Authorization ||
			p.Verification.PolicyExpires != order.PolicyExpires || p.Verification.Phase != "handover" ||
			host.at >= p.Expires || w.verifier.Authenticate(ctx, w.verifier.Pin) != nil {
			return 0, ErrTrust
		}
		return host.at, ctx.Err()
	}
	digest, err := custodyAudit(ctx, r, line, key, []access.Retirement{}, w.order, permit, nil)
	if err != nil {
		return evidence.Result{}, err
	}
	host.request = hash(request)
	host.result = evidence.Result{Outcome: "verified", Actual: p.Subject, Audit: digest}
	return host.result, nil
}

// Deliver the authenticated bytes privately before releasing P2. Reservation
// and consumption still belong to Receive during independent read-back.
func (w custodyHandover) custodyIssue(t *testing.T) []byte {
	t.Helper()
	ctx := t.Context()
	issuer := custodyOpen(t, w.issuer)
	req, err := issuer.Issue(ctx, w.plan)
	must(t, err)
	verifier := custodyOpen(t, w.verifier)
	must(t, verifier.Host.Trust(ctx, w.plan.Audience, w.plan))
	n := len(req) - ed25519.SignatureSize
	if n <= 0 || verifier.Host.Verify(ctx, w.plan.Issuer, req[:n], req[n:]) != nil {
		t.Fatal("instruction failed private delivery")
	}
	return bytes.Clone(req)
}

// The issuer must retain the exact instruction before the exposure gate.
func (w custodyHandover) custodyDeliver(t *testing.T, prepared *policychange.Prepared, prefix []outergit.Entry, req []byte, expose policychange.Gate) outergit.Envelope {
	t.Helper()
	ctx := t.Context()
	issuer := custodyOpen(t, w.issuer)
	authorized := false
	env, err := prepared.Deliver(ctx, func(ctx context.Context, d policychange.Delivery) error {
		stored, reply, err := issuer.Store.Load(ctx, w.plan.ID)
		if err != nil || !bytes.Equal(stored, req) || reply != nil || w.plan.Subject != d.Policy ||
			w.plan.Verification.Authorization != d.Intent.Authorization || w.order.Recipient != d.Intent.Verifier ||
			w.plan.Scope != d.Comparison.Scope || w.plan.Operation != d.Comparison.Attempt ||
			prefix[len(prefix)-1].ID != d.Intent.Authorization.Commit {
			return ErrTrust
		}
		authorized = true
		return ctx.Err()
	}, func(ctx context.Context, d policychange.Delivery) error {
		if !authorized || !reflect.DeepEqual(d, prepared.Metadata()) {
			return ErrTrust
		}
		return expose(ctx, d)
	})
	must(t, err)
	return env
}
