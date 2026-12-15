//go:build ed25519lab && ((darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android))

package policychange

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/labsign"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func source(b []byte) io.ReadCloser { return io.NopCloser(bytes.NewReader(b)) }

// One synthetic proof batch. No persistent host or stored key material.
type proofs map[[32]byte][]byte

func (p proofs) Reserve(_ context.Context, _ [32]byte, _ int64, b []byte) error {
	id := sha256.Sum256(b)
	if p[id] != nil {
		return access.ErrProof
	}
	p[id] = bytes.Clone(b)
	return nil
}
func (p proofs) Pending(_ context.Context, id [32]byte) ([]byte, error) {
	return bytes.Clone(p[id]), nil
}
func (p proofs) Consume(_ context.Context, ids [][32]byte) error {
	if len(ids) != len(p) {
		return access.ErrProof
	}
	for _, id := range ids {
		if p[id] == nil {
			return access.ErrProof
		}
	}
	for _, b := range p {
		clear(b)
	}
	clear(p)
	return nil
}

type lab struct {
	age            *ageprovider.Provider
	profile        labsign.Profile
	codec          access.Codec
	admin          ed25519.PrivateKey
	proofSigner    access.SignProof
	secrets        map[string][]byte
	base           evidence.Checkpoint
	active         access.Directory
	epochs         []string
	policies       []access.Policy
	directories    map[string][]byte
	pending        []Abandoned
	retiredTargets []string
	retired        []access.Retirement
	calls          []string
	now            int64
}

func (f *lab) generate(t *testing.T) string {
	secret, to, err := f.age.Generate(t.Context())
	check(t, err)
	t.Cleanup(func() { clear(secret) })
	f.secrets[to] = secret
	return to
}

// Start at a synthetic authenticated D checkpoint. This lab has no data
// exporter and never builds an initial publication or touches Git.
func native(t *testing.T) *lab {
	ctx := t.Context()
	pin, err := hex.DecodeString(os.Getenv("ENGRAM_ED25519_LAB_SHA256"))
	if err != nil || len(pin) != 32 {
		t.Fatal("reviewed helper and pin required")
	}
	pub, admin, err := ed25519.GenerateKey(nil)
	check(t, err)
	t.Cleanup(func() { clear(admin) })
	profile, err := labsign.NewNative(ctx, pub, os.Getenv("ENGRAM_ED25519_LAB_HELPER"), [32]byte(pin), 5*time.Second)
	check(t, err)
	age, err := ageprovider.Open(ctx, os.Getenv("ENGRAM_TEST_AGE_DIR"))
	check(t, err)
	codec, err := profile.Codec(age)
	check(t, err)
	f := &lab{age: age, profile: profile, codec: codec, admin: admin, secrets: make(map[string][]byte), now: 100, base: base()}
	f.base.Root = digest(pub)
	writer, private, err := ed25519.GenerateKey(nil)
	check(t, err)
	clear(private)
	f.active = access.Directory{
		Scope: access.Scope{Channel: f.base.Channel, Revision: 1, Epoch: 1}, Recipient: f.generate(t), Recovery: f.generate(t), Expires: 500,
		Members: []access.Member{{Recipient: f.generate(t), Role: access.Writer, WriterKey: hex.EncodeToString(writer)}},
	}
	f.epochs = []string{f.active.Recipient}
	raw, err := codec.EncodeDirectory(ctx, f.active)
	check(t, err)
	defer clear(raw)
	cipher, err := age.Encrypt(ctx, ageprovider.SingleControl, f.epochs, source(raw))
	check(t, err)
	f.policies = []access.Policy{{Scope: f.active.Scope, ID: f.base.Policy, KeyStanzas: 2, AccessStanzas: 1}}
	f.directories = map[string][]byte{f.base.Policy: cipher}
	return f
}

func (f *lab) next(t *testing.T, rotate bool) access.Directory {
	d := f.active
	d.Members = slices.Clone(d.Members)
	d.Revision++
	if rotate {
		d.Epoch++
		d.Recipient = f.generate(t)
	}
	return d
}

func (f *lab) ring(t *testing.T, d access.Directory, epochs []string) *access.Ring {
	keys := make([][]byte, len(epochs))
	for j, to := range epochs {
		keys[j] = f.secrets[to]
	}
	ring, err := f.codec.NewRing(t.Context(), d.Scope, keys)
	check(t, err)
	t.Cleanup(ring.Destroy)
	return ring
}

func (f *lab) audit(t *testing.T, ring *access.Ring, to string, recovery bool) *access.History {
	trust := access.Trust{Channel: f.base.Channel, Administrator: hex.EncodeToString(f.admin.Public().(ed25519.PublicKey)), Retired: append([]access.Retirement{}, f.retired...)}
	for _, a := range f.pending {
		trust.Retired = append(trust.Retired, a.OnAbandon...)
	}
	view := access.View{Recipient: to, Now: f.now, RecoveryAudit: recovery}
	h, err := f.codec.Audit(t.Context(), trust, ring, f.policies, view, func(ctx context.Context, p access.Policy, key []byte) ([]byte, error) {
		return f.age.Decrypt(ctx, ageprovider.SingleControl, 1, key, source(f.directories[p.ID]))
	})
	check(t, err)
	return h
}

func (f *lab) proof(t *testing.T, m access.Member, store proofs) access.Evidence {
	ctx := t.Context()
	enrollment := access.Enrollment{Request: access.Request{Channel: f.base.Channel, Member: m}, PolicyID: f.base.Policy}
	encrypted, err := f.codec.Issue(ctx, enrollment, f.now, f.now+20, store, func(ctx context.Context, to string, b []byte) ([]byte, error) {
		return f.age.Encrypt(ctx, ageprovider.SingleControl, []string{to}, source(b))
	})
	check(t, err)
	raw, err := f.age.Decrypt(ctx, ageprovider.SingleControl, 1, f.secrets[m.Recipient], source(encrypted))
	check(t, err)
	defer clear(raw)
	response, err := f.codec.Respond(ctx, enrollment, raw, f.now, f.proofSigner)
	check(t, err)
	return access.Evidence{Request: enrollment.Request, OperatorVerified: true, Response: response}
}

func (f *lab) sign(kind string) wire.RecordSigner {
	return func(_ context.Context, k string, raw []byte) ([]byte, error) {
		f.calls = append(f.calls, k)
		r, err := wire.ParseRecord(raw)
		if err != nil || k != kind || r.Kind != kind || r.Channel != f.base.Channel || r.Policy != f.base.Policy {
			return nil, errors.New("private signer detail")
		}
		return ed25519.Sign(f.admin, raw), nil
	}
}

func (f *lab) approved(t *testing.T, d access.Directory, recovery bool) Input {
	ctx := t.Context()
	f.calls = nil
	parent := f.base
	if n := len(f.pending); n > 0 {
		parent = f.pending[n-1].Authorization
	}
	opener := f.active.Recovery
	if !recovery {
		opener = f.active.Members[0].Recipient
	}
	h := f.audit(t, f.ring(t, f.active, f.epochs), opener, recovery)
	ap := access.Parent{PolicyID: parent.Policy, RecordID: parent.Record, CommitID: parent.Commit, Superseding: len(f.pending) > 0}
	proposal := access.Review{Parent: ap, Proposed: d, FullHistoryApproved: true, RecoveryApproved: recovery}
	m := mandate("authorize " + parent.Record)
	review := Review{Mandate: m, Parent: parent, Recovery: recovery}
	if recovery || f.active.Recovery != d.Recovery {
		proposal.Verifier = d.Recovery
		review.Verifier = hash(d.Recovery)
	}
	store := proofs{}
	if d.Recovery != f.active.Recovery {
		proposal.Evidence = append(proposal.Evidence, f.proof(t, access.Member{Recipient: d.Recovery, Role: access.Recovery}, store))
	}
	for _, member := range d.Members {
		if !slices.ContainsFunc(f.active.Members, func(old access.Member) bool {
			return old.Recipient == member.Recipient && (member.Role != access.Writer || old.WriterKey == member.WriterKey)
		}) {
			proposal.Evidence = append(proposal.Evidence, f.proof(t, member, store))
		}
	}
	raw, err := f.codec.EncodeDirectory(ctx, d)
	check(t, err)
	review.Directory = digest(raw)
	clear(raw)
	approval, err := h.Approve(ctx, ap, proposal, f.now, store)
	check(t, err)
	epochs := slices.Clone(f.epochs)
	if d.Epoch != f.active.Epoch {
		epochs = append(epochs, d.Recipient)
	}
	for _, to := range epochs {
		review.Epochs = append(review.Epochs, hash(to))
	}
	return Input{
		Base: f.base, Active: f.active, RetiredTargets: append([]string{}, f.retiredTargets...), Superseded: f.pending,
		Review: review, Approval: approval, Ring: f.ring(t, d, epochs),
		Profile: f.profile, Age: f.age, Administrator: f.admin.Public().(ed25519.PublicKey),
		Deadline: 800, Limits: wire.Limits{Records: 2, Bytes: 1 << 20},
		Now: func(context.Context) (int64, error) { return f.now, nil }, SignAuthorization: f.sign(wire.Authorize),
	}
}

func (f *lab) release() Release {
	return Release{
		Mandate: mandate("release " + f.base.Record),
		Confirm: func(_ context.Context, i Intent, m Mandate) (Comparison, error) {
			f.calls = append(f.calls, "confirm")
			i.Recipients[0] = "changed"
			return Comparison{Mandate: m, Head: i.Authorization, Digest: hash("independent comparison"), Observed: f.now, ValidUntil: 760}, nil
		},
		SignPolicy: f.sign(wire.Policy),
	}
}

func verifyRecord(t *testing.T, in Input, e outergit.Envelope, parent, head evidence.Checkpoint, kind string) {
	t.Helper()
	_, err := labsign.Commit(t.Context(), outergit.Entry{ID: head.Commit, Parent: parent.Commit, Envelope: e})
	check(t, err)
	r, err := wire.ParseRecord(e.Record)
	check(t, err)
	id, err := wire.RecordID(e.Record, e.Signature)
	check(t, err)
	if !ed25519.Verify(in.Administrator, e.Record, e.Signature) || id != head.Record || r.Kind != kind ||
		r.Binding != (wire.Binding{Channel: parent.Channel, Ref: parent.Ref, Outer: parent.Outer}) ||
		r.Policy != parent.Policy || r.Previous != parent.Record || r.Parent != parent.Commit ||
		r.Sequence != parent.Sequence+1 || head.Sequence != r.Sequence || head.Tip != parent.Tip || head.Binding != parent.Binding ||
		r.Revision != head.Revision || r.Epoch != head.Epoch || r.Target != head.Target || r.Deadline != head.Deadline {
		t.Fatal("wrong signed transition")
	}
}

func (f *lab) build(t *testing.T, in Input) *Pending {
	e, p, err := Build(t.Context(), in)
	check(t, err)
	i := p.Intent()
	verifyRecord(t, in, e, i.Parent, i.Authorization, wire.Authorize)
	if len(e.Payloads) != 0 || i.Parent != in.Review.Parent || i.Authorization.Policy != in.Base.Policy ||
		i.Authorization.Revision != in.Base.Revision || i.Authorization.Epoch != in.Base.Epoch || i.Authorization.Deadline != in.Deadline ||
		bytes.Contains(e.Record, []byte(i.Parent.Tip)) || !slices.Equal(f.calls, []string{wire.Authorize}) ||
		!slices.Equal(i.OnAbandon, in.Approval.OnAbandon()) {
		t.Fatal("wrong phase one boundary")
	}
	// A, intent and input are isolated from private staging.
	e.Record[0] ^= 1
	i.Recipients[0] = "changed"
	in.Review.Epochs[0] = "changed"
	in.Ring.Destroy()
	return p
}

// Exercise both private gates. Check the actual anonymous age files with
// every authorized and removed identity, then audit all historical directories.
func (f *lab) change(t *testing.T, d access.Directory, recovery bool) Delivery {
	ctx := t.Context()
	in := f.approved(t, d, recovery)
	p := f.build(t, in)
	intent := p.Intent()
	alias := *p
	release := f.release()
	signed, err := p.Prepare(ctx, release)
	check(t, err)
	if again, err := alias.Prepare(ctx, release); again != nil || err != ErrSpent {
		t.Fatal("repeated policy signature")
	}
	want := signed.Metadata()
	if !reflect.DeepEqual(intent, want.Intent) || want.Comparison.Mandate != release.Mandate ||
		want.Policy.Policy != want.Policy.Record || want.Policy.Epoch != d.Epoch || want.Policy.Revision != d.Revision ||
		want.Intent.PolicyExpires != d.Expires || want.Policy.Target != "" || want.Policy.Deadline != 0 {
		t.Fatal("changed private intent")
	}
	gate := func(label string) Gate {
		return func(_ context.Context, got Delivery) error {
			if !reflect.DeepEqual(got, want) {
				t.Fatal("gate received substituted release")
			}
			f.calls = append(f.calls, label)
			got.Intent.Epochs[0], got.Intent.Recipients[0] = "changed", "changed"
			if len(got.Intent.OnAbandon) > 0 {
				got.Intent.OnAbandon[0].Fingerprint = "changed"
			}
			if len(got.Intent.Removed) > 0 {
				got.Intent.Removed[0] = "changed"
			}
			return nil
		}
	}
	copy := *signed
	env, err := signed.Deliver(ctx, gate("authorize"), gate("expose"))
	check(t, err)
	if again, err := copy.Deliver(ctx, nil, nil); err != ErrSpent || again.Record != nil || !reflect.DeepEqual(signed.Metadata(), want) ||
		!slices.Equal(f.calls, []string{wire.Authorize, "confirm", wire.Policy, "authorize", "expose"}) {
		t.Fatal("repeated or misordered release")
	}
	verifyRecord(t, in, env, intent.Authorization, want.Policy, wire.Policy)
	directory, keys := env.Payloads["access.age"], env.Payloads["keys.age"]
	target, err := wire.PolicyTarget(directory, keys)
	check(t, err)
	if target != intent.Authorization.Target || digest(env.Record) != intent.PolicyDigest || len(env.Payloads) != 2 {
		t.Fatal("payload commitment mismatch")
	}
	plain, err := f.age.Decrypt(ctx, ageprovider.SingleControl, 1, f.secrets[d.Recipient], source(directory))
	check(t, err)
	defer clear(plain)
	if digest(plain) != intent.Directory {
		t.Fatal("directory substitution")
	}
	recipients := in.Approval.Recipients()
	expected := make([]string, len(recipients))
	for j, to := range recipients {
		expected[j] = hash(to)
	}
	slices.Sort(expected)
	if !slices.Equal(intent.Recipients, expected) {
		t.Fatal("exposure set mismatch")
	}
	if f.active.Epoch != d.Epoch {
		f.epochs = append(f.epochs, d.Recipient)
	}
	f.active, f.base = d, want.Policy
	f.policies = append(f.policies, access.Policy{Scope: d.Scope, ID: f.base.Policy, KeyStanzas: len(recipients), AccessStanzas: 1, Superseded: len(f.pending) > 0})
	f.directories[f.base.Policy] = directory
	for _, old := range f.pending {
		f.retiredTargets = append(f.retiredTargets, old.Authorization.Target)
		f.retired = append(f.retired, old.OnAbandon...)
	}
	f.pending = nil
	for to, secret := range f.secrets {
		b, err := f.age.Decrypt(ctx, ageprovider.Keyring, len(recipients), secret, source(keys))
		if !slices.Contains(recipients, to) {
			if b != nil || err != ageprovider.ErrAuthentication {
				t.Fatal("unexpected keyring access or unavailable provider")
			}
			continue
		}
		check(t, err)
		ring, err := f.codec.ParseRing(ctx, d.Scope, b)
		clear(b)
		check(t, err)
		f.audit(t, ring, to, to == d.Recovery)
		ring.Destroy()
	}
	return want
}

func TestNativeGrantRemovalAndHandover(t *testing.T) {
	f := native(t)
	old := f.active
	rotated := f.change(t, f.next(t, true), false).Intent
	if len(rotated.Removed) != 0 || len(rotated.OnAbandon) != 1 || rotated.OnAbandon[0].Role != access.EpochKey {
		t.Fatal("wrong proactive rotation")
	}
	reader := f.generate(t)
	grant := f.next(t, false)
	grant.Members = append(grant.Members, access.Member{Recipient: reader, Role: access.Reader})
	added := f.change(t, grant, false).Intent
	if !slices.Equal(added.Epochs, rotated.Epochs) || len(added.Removed) != 0 ||
		!slices.Equal(added.OnAbandon, []access.Retirement{{Role: access.MemberKey, Epoch: 2, Fingerprint: hash(reader)}}) {
		t.Fatal("grant changed historical keys")
	}
	revoke := f.next(t, true)
	revoke.Members = revoke.Members[1:]
	removed := f.change(t, revoke, false)
	if !slices.Equal(removed.Intent.Removed, []string{hash(old.Members[0].Recipient)}) || removed.Policy.Epoch != 3 {
		t.Fatal("writer removal did not rotate")
	}
	f.now = f.active.Expires
	replacement := f.next(t, true)
	replacement.Expires = 1000
	replacement.Members = nil
	replacement.Recovery = f.generate(t)
	handover := f.change(t, replacement, true).Intent
	if !handover.Recovery || handover.Verifier != hash(replacement.Recovery) || len(handover.Removed) != 2 ||
		!slices.Contains(handover.Removed, hash(old.Recovery)) || !slices.Contains(handover.Removed, hash(reader)) ||
		len(handover.Epochs) != 4 || !slices.Equal(handover.Recipients, []string{handover.Verifier}) {
		t.Fatal("wrong complete custody replacement")
	}
}

func TestNativeSupersessions(t *testing.T) {
	f := native(t)
	for n := range 3 {
		proposal := f.next(t, true)
		if n == 0 {
			proposal.Members = append(proposal.Members, access.Member{Recipient: f.generate(t), Role: access.Reader})
		}
		in := f.approved(t, proposal, false)
		in.Deadline = f.now + 1
		i := f.build(t, in).Intent()
		f.pending = append(f.pending, Abandoned{Parent: i.Parent, Authorization: i.Authorization, Closure: hash("closed " + i.Authorization.Record), OnAbandon: i.OnAbandon})
		f.now++
	}
	last := f.pending[2].Authorization
	final := f.change(t, f.next(t, true), false)
	if final.Intent.Parent != last || final.Intent.Authorization != final.Comparison.Head ||
		final.Intent.Authorization.Sequence != 7 || final.Policy.Sequence != 8 ||
		final.Policy.Revision != 2 || final.Policy.Epoch != 2 || len(final.Intent.OnAbandon) != 1 {
		t.Fatal("did not advance exactly once from last accepted policy")
	}
	renewal := f.next(t, false)
	renewal.Expires++
	next := f.change(t, renewal, false)
	if next.Policy.Epoch != 2 || len(next.Intent.OnAbandon) != 0 || next.Intent.Parent != final.Policy {
		t.Fatal("renewal changed epoch after completed supersession")
	}
}

func TestNativeSigningKeyOnly(t *testing.T) {
	f := native(t)
	pub, private, err := ed25519.GenerateKey(nil)
	check(t, err)
	defer clear(private)
	f.proofSigner = func(_ context.Context, key string, raw []byte) ([]byte, error) {
		if key != hex.EncodeToString(pub) {
			return nil, access.ErrKey
		}
		return ed25519.Sign(private, raw), nil
	}
	proposal := f.next(t, false)
	proposal.Members[0].WriterKey = hex.EncodeToString(pub)
	got := f.change(t, proposal, false)
	if got.Policy.Epoch != 1 || len(got.Intent.Removed) != 0 ||
		!slices.Equal(got.Intent.OnAbandon, []access.Retirement{{Role: access.WriterKey, Epoch: 1, Fingerprint: digest(pub)}}) {
		t.Fatal("writer replacement changed decryption access")
	}
}

func TestNativeRefusals(t *testing.T) {
	f := native(t)
	f.change(t, f.next(t, true), false)
	for _, test := range []string{"directory", "historical epoch", "wrong ring", "byte limit", "approval reuse", "clock rollback", "changed file", "changed record", "wrong signer", "expired during signing"} {
		t.Run(test, func(t *testing.T) {
			f.now = 110
			proposal := f.next(t, false)
			in := f.approved(t, proposal, false)
			ctx := t.Context()
			want := ErrInvalid
			switch test {
			case "directory":
				in.Review.Directory = hash("substituted")
			case "historical epoch":
				in.Review.Epochs[0] = hash(f.active.Recovery)
			case "wrong ring":
				in.Ring = f.ring(t, proposal, []string{f.active.Recovery, proposal.Recipient})
			case "byte limit":
				in.Limits.Bytes = 128
				want = ErrLimit
			case "approval reuse":
				_, _, err := Build(ctx, in)
				check(t, err)
				f.calls = nil
				want = ErrDenied
			default:
				p := f.build(t, in)
				r := f.release()
				switch test {
				case "clock rollback":
					f.now--
					want = ErrTime
				case "changed file":
					p.stage.keys[0] ^= 1
				case "changed record":
					p.stage.policy.Previous = hash("other")
				case "wrong signer":
					r.SignPolicy = func(context.Context, string, []byte) ([]byte, error) { return make([]byte, 64), nil }
					want = ErrDenied
				case "expired during signing":
					sign := r.SignPolicy
					r.SignPolicy = func(ctx context.Context, k string, raw []byte) ([]byte, error) {
						f.now = proposal.Expires
						return sign(ctx, k, raw)
					}
					want = ErrTime
				}
				if signed, err := p.Prepare(ctx, r); signed != nil || err != want || test != "expired during signing" && slices.Contains(f.calls, wire.Policy) {
					t.Fatalf("unprotected signing attempt: %v", err)
				}
				if signed, err := p.Prepare(ctx, r); signed != nil || err != ErrSpent {
					t.Fatal("failed attempt was reusable")
				}
				return
			}
			if env, p, err := Build(ctx, in); err != want || p != nil || env.Record != nil || len(f.calls) > 0 {
				t.Fatalf("signed an unreviewed decision or unexpected error: %v", err)
			}
		})
	}
}

func TestNativeHandoffFailures(t *testing.T) {
	f := native(t)
	for _, test := range []string{"missing gate", "denied", "failed exposure", "expired after exposure", "canceled", "corrupt P"} {
		t.Run(test, func(t *testing.T) {
			f.now = 100
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			p := f.build(t, f.approved(t, f.next(t, false), false))
			signed, err := p.Prepare(ctx, f.release())
			check(t, err)
			copy := *signed
			want := ErrDenied
			var authorized, exposed bool
			gate := func(context.Context, Delivery) error {
				authorized = true
				if test == "denied" {
					return errors.New("private controller detail")
				}
				return nil
			}
			expose := func(context.Context, Delivery) error {
				if !authorized {
					t.Fatal("exposure without authorization")
				}
				exposed = true
				switch test {
				case "failed exposure":
					return errors.New("private journal failure")
				case "expired after exposure":
					f.now = f.active.Expires
				case "canceled":
					cancel()
				}
				return nil
			}
			switch test {
			case "missing gate":
				expose = nil
				want = ErrCapability
			case "expired after exposure":
				want = ErrTime
			case "canceled":
				want = ErrCanceled
			case "corrupt P":
				signed.state.envelope.Payloads["access.age"][0] ^= 1
				want = ErrInvalid
			}
			env, err := signed.Deliver(ctx, gate, expose)
			if err != want || !reflect.DeepEqual(env, outergit.Envelope{}) || authorized != (test != "missing gate" && test != "corrupt P") ||
				exposed != (authorized && test != "denied") {
				t.Fatalf("incorrect handoff result: %v", err)
			}
			if again, err := copy.Deliver(ctx, gate, expose); again.Record != nil || err != ErrSpent {
				t.Fatal("second handoff")
			}
		})
	}
}

func TestNativeConcurrentCopies(t *testing.T) {
	f := native(t)
	f.base.Inner, f.base.Outer = "sha256", "sha1"
	f.base.Commit, f.base.Tip = hash("commit")[:40], hash("tip")
	ctx := t.Context()
	p := f.build(t, f.approved(t, f.next(t, false), false))
	r := f.release()
	var prepared atomic.Pointer[Prepared]
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			alias := *p
			out, err := alias.Prepare(ctx, r)
			if err == ErrSpent && out == nil {
				return
			}
			if err != nil || out == nil || !prepared.CompareAndSwap(nil, out) {
				t.Error("wrong signing count")
			}
		})
	}
	wg.Wait()
	if prepared.Load() == nil {
		t.Fatal("missing policy")
	}
	var calls atomic.Int32
	gate := func(context.Context, Delivery) error { calls.Add(1); return nil }
	for range 12 {
		wg.Go(func() {
			alias := *prepared.Load()
			env, err := alias.Deliver(ctx, gate, gate)
			if err == ErrSpent && env.Record == nil {
				return
			}
			if err != nil || env.Kind != outergit.Policy {
				t.Error("wrong concurrent result")
			}
		})
	}
	wg.Wait()
	if calls.Load() != 2 || !slices.Equal(f.calls, []string{wire.Authorize, "confirm", wire.Policy}) {
		t.Fatal("concurrent capability reuse")
	}
}
