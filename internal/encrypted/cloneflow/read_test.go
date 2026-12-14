//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
)

func TestSyntheticAuthorityAndPins(t *testing.T) {
	f := fixtureFor(t, "sha1", "sha256")
	ctx := t.Context()
	bad := f.cfg
	bad.Binding.Destination = hash([]byte("other"))
	if other, err := Open(ctx, bad); other != nil || !errors.Is(err, ErrTrust) {
		t.Fatal("wrong endpoint accepted")
	}
	bad = f.cfg
	bad.Root, _, _ = ed25519.GenerateKey(rand.Reader)
	if other, err := Open(ctx, bad); other != nil || !errors.Is(err, ErrTrust) {
		t.Fatal("substituted root accepted")
	}
	bad = f.cfg
	bad.PointPin[0] ^= 1
	if other, err := Open(ctx, bad); other != nil || !errors.Is(err, ErrTrust) {
		t.Fatal("changed provider accepted")
	}
	approval, ring, _, _ := f.publisher.approve(t, f.writer, f.member.Identity, f.expires)
	defer ring.Destroy()
	if len(approval.Recipients()) != 3 {
		t.Fatal("unexpected recipient inventory")
	}
	j, state := f.createJournal(t, hash([]byte("independent test authority")))
	if _, r, err := f.publisher.Receive(ctx, j, state.Generation, Material{}, nil); err == nil || r.Data != nil {
		t.Fatal("absent channel produced data")
	}
	// Independent creator authority does not imply membership approval.
	p := clonejournal.Pin{Binding: f.cfg.Binding, Checkout: j.Pin.Checkout, Branch: j.Pin.Branch, Approval: j.Pin.Approval, Grant: f.member.Grant}
	invited := journal(t, p)
	if _, err := invited.Create(ctx, func(context.Context, clonejournal.Pin) error { return nil }); err == nil {
		t.Fatal("invitation missing minimum")
	}
}

func TestNoLivePrivilegeFromPendingHold(t *testing.T) {
	f := fixtureFor(t, "sha256", "sha1")
	ctx := t.Context()
	grant := f.member.Grant
	p := clonejournal.Pin{Binding: f.cfg.Binding, Branch: "refs/heads/synthetic", Checkout: hash([]byte("checkout")), Approval: hash([]byte("pending")), Grant: grant}
	p.Minimum = evidence.Checkpoint{Binding: p.Binding, Sequence: 1, Commit: hash([]byte("a1"))[:40], Record: hash([]byte("record")), Target: hash([]byte("target")), Deadline: f.expires}
	j := journal(t, p)
	if _, err := j.Create(ctx, func(context.Context, clonejournal.Pin) error { return nil }); err == nil {
		t.Fatal("pending A1 accepted as live invitation")
	}
}

func TestIndependentReaderAgreement(t *testing.T) {
	f := fixtureFor(t, "sha1", "sha1")
	head, receipt := f.create(t)
	cfg := f.cfg
	cfg.Scratch = private(t)
	other, err := Open(t.Context(), cfg)
	must(t, err)
	// The witness has its own authenticated private floor, not a value
	// drawn from the request or the advertised ref. Refresh it before
	// answering. A raw observation of that ref would be insufficient.
	invite := issue(t, f.publisher.profile, evidence.Plan{
		Purpose: evidence.Invitation, Operation: nonce(), Subject: head, Grant: f.member.Grant,
		Scope: hash([]byte(receipt + "observer")), Expires: f.expires - 60,
	}, "administrator", "member")
	pin := clonejournal.Pin{Binding: cfg.Binding, Branch: "refs/heads/observer", Checkout: hash([]byte(cfg.Scratch)),
		Approval: hash(invite.raw), Minimum: head, Grant: f.member.Grant}
	j := journal(t, pin)
	state, err := j.Create(t.Context(), func(ctx context.Context, p clonejournal.Pin) error {
		if p != pin || p.Minimum != invite.plan.Subject || p.Grant != invite.plan.Grant {
			return ErrTrust
		}
		_, e := invite.to.Receive(ctx, invite.plan, invite.raw, nil)
		return e
	})
	must(t, err)
	answer := func(ctx context.Context, p evidence.Plan) (evidence.Result, error) {
		floor := j.Pin.Minimum
		if p.Subject != floor || p.Scope != hash([]byte(receipt)) {
			return evidence.Result{}, ErrTrust
		}
		verified, result, e := other.Receive(ctx, j, state.Generation, f.member, nil)
		if e != nil || result.Checkpoint != p.Subject || verified.Observed.Head != p.Subject || verified.RefreshRequired || len(verified.Holds) != 0 {
			return evidence.Result{}, ErrAudit
		}
		state = verified
		return evidence.Result{Outcome: "equal", Actual: result.Checkpoint, Floor: floor, Observed: verified.Observed.At}, nil
	}
	request := issue(t, f.publisher.profile, evidence.Plan{
		Purpose: evidence.Comparison, Subject: head, Scope: hash([]byte(receipt)), Operation: nonce(), Expires: f.expires - 120,
	}, "operator", "observer")
	otherLine := request.plan
	otherLine.Subject.Record = hash([]byte("other same-height line"))
	if _, err := answer(t.Context(), otherLine); err == nil {
		t.Fatal("compared incompatible histories by height")
	}
	digest, err := request.exchange(t.Context(), answer)
	must(t, err)
	if digest == "" || receipt == "" || state.Observed.Head != head {
		t.Fatal("missing comparison or verification receipt")
	}
}

func TestPrivateEvidenceIsNotDiagnosticOutput(t *testing.T) {
	const marker = "private-destination-marker"
	for _, value := range []any{
		Config{Bare: marker},
		Reader{bare: marker},
		Material{Identity: []byte(marker)},
		Result{Digest: marker},
	} {
		if strings.Contains(fmt.Sprintf("%#v %v", value, value), marker) {
			t.Fatal("private formatted output")
		}
		if data, err := json.Marshal(value); err == nil || len(data) > 0 {
			t.Fatal("private JSON output")
		}
	}
}
