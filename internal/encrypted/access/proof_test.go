package access

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestProofTranscriptAndPendingApplication(t *testing.T) {
	ctx := t.Context()
	e := Enrollment{Request{channel, north}, id(7)}
	s := newLedger()
	first := issue(t, s, e)
	second := issue(t, s, e)
	prefix := fmt.Sprintf("engram-enrollment/v1-draft.2\nchannel %s\npolicy %s\nrole writer\n"+
		"recipient %x\nwriter %x\nexpires 1600\nnonce ", channel, id(7),
		sha256.Sum256([]byte("env1")), sha256.Sum256(syntheticKey(2).Public().(ed25519.PublicKey)))
	if !bytes.HasPrefix(first, []byte(prefix)) || len(first) != len(prefix)+65 || bytes.Equal(first, second) {
		t.Fatal("wrong challenge bytes or repeated nonce")
	}
	line := []byte(fmt.Sprintf("engram-proof/v1-draft.2 %x\n", sha256.Sum256(first)))
	got, err := codec.Respond(ctx, e, first, now, sign)
	must(t, err)
	if !bytes.Equal(got, append(bytes.Clone(line), ed25519.Sign(syntheticKey(2), line)...)) {
		t.Fatal("signature must cover exactly the domain-separated line")
	}
	for _, bad := range []Enrollment{
		{e.Request, id(8)}, {e.Request, "-"}, {Request{strings.Repeat("b", 32), north}, id(7)},
		{Request{channel, Member{"env1", Reader, ""}}, id(7)},
		{Request{channel, Member{"env1", Writer, public(3)}}, id(7)},
		{Request{channel, Member{"env3", Writer, public(2)}}, id(7)},
	} {
		_, err := codec.Respond(ctx, bad, first, now, nil)
		if err != ErrProof {
			t.Fatal("wrong enrollment reached signing")
		}
	}
	noSign := func(context.Context, string, []byte) ([]byte, error) {
		t.Fatal("unexpected signing oracle")
		return nil, nil
	}
	for _, bad := range [][]byte{
		first[:len(first)-1], append(bytes.Clone(first), '\n'), []byte("arbitrary message"),
		bytes.Replace(first, []byte("draft.2"), []byte("draft.1"), 1),
		bytes.Replace(first, []byte("1600"), []byte("1601"), 1),
		bytes.Replace(first, []byte("1600"), []byte("01001"), 1),
		bytes.Replace(first, []byte("1600"), []byte("1000"), 1),
		[]byte(prefix + strings.Repeat("A", 64) + "\n"), bytes.Repeat([]byte{'x'}, 513),
	} {
		_, err := codec.Respond(ctx, e, bad, now, noSign)
		rejected(t, err)
	}
	for _, m := range []Member{south, custodian} {
		pending := Enrollment{Request{channel, m}, "-"}
		b := issue(t, s, pending)
		if !bytes.Contains(b, []byte("policy -\n")) || !bytes.Contains(b, []byte("writer -\n")) {
			t.Fatal("incorrect absent fields")
		}
		answer, err := codec.Respond(ctx, pending, b, now, noSign)
		must(t, err)
		if len(answer) != lineSize {
			t.Fatal("unexpected signature")
		}
		_, err = codec.verifyProof(ctx, pending, append(answer, 0), now, s)
		rejected(t, err)
	}
	_, err = codec.Respond(ctx, e, first, 1600, noSign)
	rejected(t, err)
	_, err = codec.Respond(ctx, e, first, now, nil)
	rejected(t, err)
	_, err = codec.Respond(ctx, e, first, now, func(context.Context, string, []byte) ([]byte, error) {
		return ed25519.Sign(syntheticKey(3), line), nil
	})
	rejected(t, err)
	for _, expiry := range []int64{0, now, now + 601, 1<<63 - 1} {
		_, err := codec.Issue(ctx, e, now, expiry, s, func(context.Context, string, []byte) ([]byte, error) {
			t.Fatal("invalid deadline reached encryption")
			return nil, nil
		})
		rejected(t, err)
	}
	_, err = codec.Issue(ctx, e, now, now+10, s, nil)
	rejected(t, err)
	var borrowed []byte
	out, err := codec.Issue(ctx, e, now, now+10, s, func(_ context.Context, _ string, b []byte) ([]byte, error) {
		borrowed = b
		return b, privateFailure
	})
	rejected(t, err)
	if out != nil || !bytes.Equal(borrowed, make([]byte, len(borrowed))) {
		t.Fatal("challenge leaked")
	}
}

func TestExplicitApprovalAndAtomicProofConsumption(t *testing.T) {
	ctx := t.Context()
	h, err := codec.Genesis(ctx, trust())
	must(t, err)
	s := newLedger()
	r := reviewed(directory(1, 1, north))
	attempt := func(review Review) {
		t.Helper()
		a, err := h.Approve(ctx, creation, review, now, s)
		rejected(t, err)
		if a != nil {
			t.Fatal("partial approval")
		}
	}
	attempt(r) // a key found in Git
	r.Evidence = []Evidence{proof(t, s, "-", north)}
	attempt(r) // missing custodian
	r.Evidence = append(r.Evidence, proof(t, s, "-", custodian))
	r.FullHistoryApproved = false
	attempt(r)
	r.FullHistoryApproved = true
	r.Evidence[0].OperatorVerified = false
	attempt(r)
	r.Evidence[0].OperatorVerified = true
	r.Parent.RecordID = id(7)
	attempt(r)
	r.Parent = creation
	r.Verifier = "env4"
	attempt(r)
	r.Verifier = "env1"
	original := r.Evidence[0].Response
	badSig := bytes.Clone(original)
	badSig[len(badSig)-1] ^= 1
	for _, b := range [][]byte{
		original[:lineSize], original[:len(original)-1], append(bytes.Clone(original), 'x'),
		bytes.Replace(original, []byte("draft.2"), []byte("draft.1"), 1), badSig,
		append(bytes.Clone(original[:lineSize]), ed25519.Sign(syntheticKey(3), original[:lineSize])...),
	} {
		r.Evidence[0].Response = b
		attempt(r)
	}
	r.Evidence[0].Response = original
	changed := r
	changed.Proposed = directory(1, 1, Member{"env1", Writer, public(3)})
	attempt(changed)
	s.fail = true
	attempt(r)
	s.fail = false
	// Use a separate timeline so no clock or expired challenge is reset.
	expiring := newLedger()
	late := r
	late.Evidence = []Evidence{proof(t, expiring, "-", north), proof(t, expiring, "-", custodian)}
	expiring.clock = now + 600 // expiration between validation and atomic consumption
	_, err = h.Approve(ctx, creation, late, now, expiring)
	rejected(t, err)
	_, err = h.Approve(ctx, creation, late, expiring.clock, expiring)
	rejected(t, err)

	var successes atomic.Int32
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			a, err := h.Approve(ctx, creation, r, now, s)
			if err == nil && a != nil {
				successes.Add(1)
			} else if err != ErrProof {
				t.Error("unexpected race result")
			}
		})
	}
	wg.Wait()
	if successes.Load() != 1 {
		t.Fatal("proof was lost or spent twice")
	}
	attempt(r)
	for _, b := range s.entries {
		if b != nil {
			t.Fatal("consumption must spend the entire batch")
		}
	}
}

func TestApprovalBindsActivePolicyAndUnchangedParent(t *testing.T) {
	ctx := t.Context()
	s := newLedger()
	h := audit(t, trust(), View{"env1", now, false}, directory(1, 1, north))
	r := reviewed(directory(2, 1, north, south))
	r.Evidence = []Evidence{proof(t, s, "-", south)}
	_, err := h.Approve(ctx, r.Parent, r, now, s)
	rejected(t, err)
	r.Evidence[0] = proof(t, s, id(1), south)
	for _, p := range []Parent{{id(1), id(99), r.Parent.CommitID, false}, {id(1), r.Parent.RecordID, strings.Repeat("b", 40), false}, creation} {
		_, err := h.Approve(ctx, p, r, now, s)
		rejected(t, err)
	}
	_, err = h.Approve(ctx, r.Parent, r, now, nil)
	rejected(t, err)
	a, err := h.Approve(ctx, r.Parent, r, now, s)
	must(t, err)
	r.Proposed.Members[1].Recipient = "env9"
	a.Recipients()[0] = "env9"
	if !slices.Equal(a.Recipients(), []string{"env2", "env1", "safe1"}) {
		t.Fatal("recipient list changed after approval")
	}
}
