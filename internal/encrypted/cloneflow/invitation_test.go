//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"encoding/hex"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
)

// The local operator provisions these inputs independently of the invitation.
// The activation receipt comes from verified handover, never from Git.
type cloneOrder struct {
	receipt, destination, branch, operation string
	minimum                                 evidence.Checkpoint
	grant                                   evidence.Grant
	expires                                 int64
}

func invitationScope(receipt, checkoutID, branch string) string {
	return hash([]byte("engram-e4-invitation\x00" + receipt + "\x00" + checkoutID + "\x00" + branch))
}

// Match the local order before consuming a signed packet and again before
// installation. The transport peer pins the exchange identities and ID.
func (o cloneOrder) match(r *Reader, pin clonejournal.Pin, packet message) (evidence.Plan, error) {
	var zero evidence.Plan
	raw, err := hex.DecodeString(o.receipt)
	if err != nil || len(raw) != 32 || o.receipt == strings.Repeat("0", 64) || hex.EncodeToString(raw) != o.receipt {
		return zero, ErrTrust
	}
	id, err := checkout.DestinationID(o.destination)
	if err != nil || r == nil || o.minimum.Binding != r.binding || pin.Creation || pin.Binding != r.binding ||
		pin.Minimum != o.minimum || pin.Grant != o.grant || pin.Checkout != id || pin.Branch != o.branch || pin.Approval != hash(packet.raw) {
		return zero, ErrTrust
	}
	want := evidence.Plan{Purpose: evidence.Invitation, ID: packet.plan.ID, Issuer: packet.plan.Issuer, Audience: packet.plan.Audience,
		Subject: o.minimum, Grant: o.grant, Expires: o.expires, Operation: o.operation, Scope: invitationScope(o.receipt, id, o.branch)}
	if packet.plan != want || time.Now().Unix() >= o.expires {
		return zero, ErrTrust
	}
	return want, nil
}

func (o cloneOrder) authenticate(r *Reader, packet message) func(context.Context, clonejournal.Pin) error {
	return func(ctx context.Context, pin clonejournal.Pin) error {
		expected, err := o.match(r, pin, packet)
		if err != nil {
			return err
		}
		_, err = packet.to.Receive(ctx, expected, packet.raw, nil)
		return err
	}
}

// Each counterexample is a separate private exchange using the very same
// pinned signer and recipient, grant, checkpoint, operation and deadline.
// The sender approved a different scope. The signature must still verify.
func signedElsewhere(t *testing.T, good message, scope string) message {
	t.Helper()
	plan := good.plan
	plan.ID, plan.Scope = nonce(), scope
	fresh := func(c evidence.Controller) evidence.Controller {
		src := c.Host.(*peer)
		p := &peer{plan: plan, self: src.self, pins: src.pins, key: src.key, profile: src.profile}
		return evidence.Controller{Host: p, Store: p}
	}
	m := message{plan: plan, from: fresh(good.from), to: fresh(good.to)}
	var err error
	m.raw, err = m.from.Issue(t.Context(), plan)
	must(t, err)
	return m
}

func checkInvitationIsolation(t *testing.T, r *Reader, order cloneOrder, pin clonejournal.Pin, good message) {
	t.Helper()
	other, err := checkout.DestinationID(filepath.Join(private(t), "restored"))
	must(t, err)
	for name, scope := range map[string]string{
		"different-receipt":     invitationScope(hash([]byte("another verified receipt")), pin.Checkout, pin.Branch),
		"different-destination": invitationScope(order.receipt, other, pin.Branch),
		"different-branch":      invitationScope(order.receipt, pin.Checkout, "refs/heads/another"),
	} {
		t.Run(name, func(t *testing.T) {
			bad := signedElsewhere(t, good, scope)
			p := pin
			// Even a freshly pinned digest of the alternative signed packet
			// cannot override the local operator's approved installation.
			p.Approval = hash(bad.raw)
			j := journal(t, p)
			if _, err := j.Create(t.Context(), order.authenticate(r, bad)); err != clonejournal.ErrInvalid {
				t.Fatal("unrelated invitation scope accepted or wrong failure")
			}
			if seal, err := j.Anchor.Load(t.Context()); err != nil || seal != (clonejournal.Seal{}) {
				t.Fatal("failed invitation created trust")
			}
			// Positive control confirms the grant did not fail for malformed
			// bytes, an invalid signature, changed peers or an earlier replay.
			_, err := bad.to.Receive(t.Context(), bad.plan, bad.raw, nil)
			must(t, err)
		})
	}
}
