package access

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"testing"
)

func TestChainedSupersessionRetiresByFingerprintAndPreservesSpentProofs(t *testing.T) {
	ctx := t.Context()
	tr := trust()
	v := View{"env1", now, false}
	s := newLedger()
	d1, d2 := directory(1, 1, north), directory(2, 2, north)
	parent := base(2)
	var spent []Evidence
	for i, epochKey := range []string{"epoch30", "epoch31"} {
		// Reconstruct from the accepted prefix and the cumulative external
		// log. Both abandoned proposals target revision 3 and epoch 3.
		h := audit(t, tr, v, d1, d2)
		applicant := Member{fmt.Sprintf("env%d", i+2), Writer, public(byte(i + 3))}
		r := reviewed(directory(3, 3, north, applicant))
		r.Parent = parent
		r.Proposed.Recipient = epochKey
		ev := proof(t, s, id(2), applicant)
		spent = append(spent, ev)
		r.Evidence = []Evidence{ev}
		a, err := h.Approve(ctx, parent, r, now, s)
		must(t, err)
		fresh := a.OnAbandon()
		if len(fresh) != 3 {
			t.Fatal("wrong number of retirements")
		}
		for _, entry := range []Retirement{
			{EpochKey, 3, fmt.Sprintf("%x", sha256.Sum256([]byte(epochKey)))},
			{MemberKey, 3, fmt.Sprintf("%x", sha256.Sum256([]byte(applicant.Recipient)))},
			{WriterKey, 3, signingFingerprint(applicant.WriterKey)},
		} {
			if !slices.Contains(fresh, entry) {
				t.Fatal("missing abandoned key or incorrect role")
			}
		}
		tr.Retired = append(tr.Retired, fresh...)
		parent.Superseding = true
		parent.RecordID = id(int64(800 + i))
	}
	h := audit(t, tr, v, d1, d2)
	for _, e := range spent {
		_, err := codec.verifyProof(ctx, Enrollment{e.Request, id(2)}, e.Response, now, s)
		if err != ErrProof {
			t.Fatal("supersession revived a spent proof")
		}
	}
	unchanged := reviewed(directory(3, 2, north))
	unchanged.Parent = parent
	if _, err := h.Approve(ctx, parent, unchanged, now, s); err != ErrHistory {
		t.Fatal("supersession must rotate")
	}
	for i, epochKey := range []string{"epoch30", "epoch31"} {
		for _, kind := range []string{"epoch", "member", "writer"} {
			d := directory(3, 3, north)
			switch kind {
			case "epoch":
				d.Recipient = epochKey
			case "member":
				d.Members = append(d.Members, Member{fmt.Sprintf("env%d", i+2), Reader, ""})
			case "writer":
				d.Members = append(d.Members, Member{"env9", Writer, public(byte(i + 3))})
			}
			r := reviewed(d)
			r.Parent = parent
			if _, err := h.Approve(ctx, parent, r, now, s); err != ErrHistory {
				t.Fatal("discarded key approved", kind)
			}
			dirs := []Directory{d1, d2, d}
			ps := records(dirs)
			ps[2].Superseded = true
			ring := makeRing(t, d.Scope, "epoch1", "epoch2", d.Recipient)
			if _, err := codec.Audit(ctx, tr, ring, ps, v, opener(dirs)); err != ErrHistory {
				t.Fatal("discarded key accepted", kind)
			}
		}
	}
	d3 := directory(3, 3, north)
	r := reviewed(d3)
	r.Parent = parent
	a, err := h.Approve(ctx, parent, r, now, s)
	must(t, err)
	if len(a.OnAbandon()) != 1 {
		t.Fatal("continuing keys marked for retirement")
	}
	expected := makeRing(t, d3.Scope, "epoch1", "epoch2", "epoch3")
	for _, wrong := range []*Ring{
		makeRing(t, d3.Scope, "epoch9", "epoch2", "epoch3"),
		makeRing(t, d3.Scope, "epoch1", "epoch2", "epoch30"),
		makeRing(t, d2.Scope, "epoch1", "epoch2"),
	} {
		err := a.Stage(ctx, wrong, func(context.Context, string, []byte, []string, []byte) error {
			t.Fatal("wrong ring reached staging")
			return nil
		})
		rejected(t, err)
	}
	var borrowed []byte
	stage := func(_ context.Context, epoch string, d []byte, to []string, b []byte) error {
		encoded, err := codec.EncodeDirectory(ctx, d3)
		must(t, err)
		if !bytes.Equal(d, encoded) || epoch != "epoch3" || !slices.Equal(to, []string{"env1", "safe1"}) ||
			!bytes.Equal(b, expected.plaintext()) {
			t.Fatal("staged files differ from the approved proposal")
		}
		borrowed = b
		return nil
	}
	copyOfApproval := *a
	must(t, a.Stage(ctx, expected, stage))
	if !bytes.Equal(borrowed, make([]byte, len(borrowed))) {
		t.Fatal("ring staging copy survived")
	}
	rejected(t, copyOfApproval.Stage(ctx, expected, stage))
	rejected(t, h.CheckWriter(3, id(3), north.WriterKey)) // staging never activates
	dirs := []Directory{d1, d2, d3}
	ps := records(dirs)
	ps[2].Superseded = true
	verified, err := codec.Audit(ctx, tr, expected, ps, v, opener(dirs))
	must(t, err)
	must(t, verified.CheckWriter(3, id(3), north.WriterKey))
	d4 := directory(4, 4, north)
	d4.Recipient = "epoch30"
	r = reviewed(d4)
	if _, err := verified.Approve(ctx, r.Parent, r, now, s); err != ErrHistory {
		t.Fatal("retirement scoped to one epoch")
	}
}

func TestRestrictedCustodyHandover(t *testing.T) {
	ctx := t.Context()
	d1 := directory(1, 1, north)
	d2 := directory(2, 2) // only the offline custodian remains
	d2.Expires = now
	d3 := directory(3, 3)
	d3.Recovery = "safe2"
	tr := trust()
	s := newLedger()
	dirs := []Directory{d1, d2}
	ring := makeRing(t, d2.Scope, "epoch1", "epoch2")
	for _, v := range []View{{"env1", now, true}, {"safe1", now, false}, {"safe2", now, true}} {
		_, err := codec.Audit(ctx, tr, ring, records(dirs), v, opener(dirs))
		rejected(t, err)
	}
	h := audit(t, tr, View{"safe1", now, true}, dirs...)
	r := reviewed(d3)
	r.Evidence = []Evidence{proof(t, s, id(2), Member{"safe2", Recovery, ""})}
	_, err := h.Approve(ctx, r.Parent, r, now, s)
	rejected(t, err) // recovery alone cannot approve
	r.RecoveryApproved = true
	r.Verifier = "safe1"
	_, err = h.Approve(ctx, r.Parent, r, now, s)
	rejected(t, err)
	r.Verifier = "safe2"
	r.Proposed.Expires = now
	_, err = h.Approve(ctx, r.Parent, r, now, s)
	rejected(t, err)
	r.Proposed = d3
	a, err := h.Approve(ctx, r.Parent, r, now, s)
	must(t, err)
	if !slices.Equal(a.Recipients(), []string{"safe2"}) {
		t.Fatal("handover includes former identities")
	}
	if !slices.Contains(a.OnAbandon(), Retirement{RecoveryKey, 3, hashText([]byte("safe2"))}) {
		t.Fatal("missing custody retirement")
	}
	after := audit(t, tr, View{"safe2", now, true}, d1, d2, d3)
	if len(after.Writers(3)) != 0 {
		t.Fatal("handover conferred writing authority")
	}
	_, err = h.Approve(ctx, r.Parent, r, now, s)
	rejected(t, err)
	ordinary := audit(t, tr, View{"env1", now, false}, d1)
	r = reviewed(directory(2, 2))
	r.Proposed.Recovery, r.Verifier = "safe2", "safe2"
	r.Evidence = []Evidence{proof(t, s, id(1), Member{"safe2", Recovery, ""})}
	_, err = ordinary.Approve(ctx, r.Parent, r, now, s)
	rejected(t, err) // full replacement requires a restricted audit even before expiry
}

func TestPrivateStagingFailureCannotReviveProof(t *testing.T) {
	ctx := t.Context()
	h, err := codec.Genesis(ctx, trust())
	must(t, err)
	s := newLedger()
	r := reviewed(directory(1, 1, north))
	r.Evidence = []Evidence{proof(t, s, "-", north), proof(t, s, "-", custodian)}
	a, err := h.Approve(ctx, creation, r, now, s)
	must(t, err)
	ring := makeRing(t, r.Proposed.Scope, "epoch1")
	failed := func(context.Context, string, []byte, []string, []byte) error { return privateFailure }
	rejected(t, a.Stage(ctx, ring, failed))
	if err := a.Stage(ctx, ring, failed); err != ErrReview {
		t.Fatal("retried failed staging")
	}
	h, err = codec.Genesis(ctx, trust())
	must(t, err)
	_, err = h.Approve(ctx, creation, r, now, s)
	rejected(t, err)
}

func TestSupersededGrantLeavesItsHistoricalEpochUsable(t *testing.T) {
	ctx := t.Context()
	tr := trust()
	d1 := directory(1, 1, north)
	h := audit(t, tr, View{"env1", now, false}, d1)
	s := newLedger()
	r := reviewed(directory(2, 1, north, south))
	r.Evidence = []Evidence{proof(t, s, id(1), south)}
	a, err := h.Approve(ctx, r.Parent, r, now, s)
	must(t, err)
	tr.Retired = a.OnAbandon()
	if !slices.Equal(tr.Retired, []Retirement{{MemberKey, 1, hashText([]byte("env2"))}}) {
		t.Fatal("same-epoch admission retired legitimate keys")
	}
	h = audit(t, tr, View{"env1", now, false}, d1)
	r = reviewed(directory(2, 2, north))
	r.Parent.Superseding = true
	r.Parent.RecordID = id(900)
	_, err = h.Approve(ctx, r.Parent, r, now, s)
	must(t, err)
	r.Proposed.Members = append(r.Proposed.Members, south)
	if _, err := h.Approve(ctx, r.Parent, r, now, s); err != ErrHistory {
		t.Fatal("abandoned recipient returned")
	}
}

func TestRestrictedRenewalIsSingleUseEvenWithoutNewKeys(t *testing.T) {
	ctx := t.Context()
	expired := directory(1, 1, north)
	expired.Expires = now
	h := audit(t, trust(), View{"env1", now, true}, expired)
	r := reviewed(directory(2, 1, north))
	r.RecoveryApproved = true
	copyOfHistory := *h
	_, err := h.Approve(ctx, r.Parent, r, now, nil)
	must(t, err)
	_, err = copyOfHistory.Approve(ctx, r.Parent, r, now, nil)
	rejected(t, err)
}

func TestMalformedAndMissingRetirementStateBlocksApproval(t *testing.T) {
	for _, entries := range [][]Retirement{
		nil, {{EpochKey, 0, id(1)}}, {{EpochKey, MaxEpochs + 1, id(1)}},
		{{MemberKey, 1, "bad"}}, {{WriterKey, 1, signingFingerprint(root)}},
		{{"", 1, id(1)}}, {{"reader", 1, id(1)}}, {{"unknown", 1, id(1)}},
	} {
		tr := trust()
		tr.Retired = entries
		_, err := codec.Genesis(t.Context(), tr)
		rejected(t, err)
	}
}

func TestRetirementsBlockRoleSwitchesAfterAbandonment(t *testing.T) {
	ctx := t.Context()
	tr := trust()
	v := View{"env1", now, false}
	first := directory(1, 1, north)
	h := audit(t, tr, v, first)
	s := newLedger()
	replacement := Member{"env1", Writer, public(4)}
	incoming := Member{"safe2", Recovery, ""}
	next := directory(2, 2, replacement, south)
	next.Recovery = incoming.Recipient
	r := reviewed(next)
	r.Evidence = []Evidence{proof(t, s, id(1), replacement), proof(t, s, id(1), incoming), proof(t, s, id(1), south)}
	a, err := h.Approve(ctx, r.Parent, r, now, s)
	must(t, err)
	tr.Retired = a.OnAbandon()
	want := []Retirement{
		{EpochKey, 2, hashText([]byte("epoch2"))},
		{RecoveryKey, 2, hashText([]byte("safe2"))},
		{MemberKey, 2, hashText([]byte("env2"))},
		{WriterKey, 2, signingFingerprint(public(4))},
	}
	if len(tr.Retired) != len(want) {
		t.Fatal("continuing member wrongly retired")
	}
	for _, entry := range want {
		if !slices.Contains(tr.Retired, entry) {
			t.Fatal("wrong retired key role")
		}
	}
	h = audit(t, tr, v, first)
	for _, change := range []func(*Directory){
		func(d *Directory) { d.Recipient = "env2" },
		func(d *Directory) { d.Recovery = "epoch2" },
		func(d *Directory) { d.Members = append(d.Members, Member{"safe2", Reader, ""}) },
		func(d *Directory) { d.Members = append(d.Members, Member{"env9", Writer, public(4)}) },
	} {
		d := directory(2, 2, north)
		d.Recipient = "epoch3"
		change(&d)
		r := reviewed(d)
		r.Parent.Superseding = true
		if _, err := h.Approve(ctx, r.Parent, r, now, nil); err != ErrHistory {
			t.Fatal("discarded key reused under a different role or owner")
		}
		dirs := []Directory{first, d}
		ps := records(dirs)
		ps[1].Superseded = true
		ring := makeRing(t, d.Scope, "epoch1", d.Recipient)
		if _, err := codec.Audit(ctx, tr, ring, ps, v, opener(dirs)); err != ErrHistory {
			t.Fatal("verifier accepted a discarded key")
		}
	}
}
