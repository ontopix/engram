//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"crypto/ed25519"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

// The plaintext source predates the destination. Preserve an independently
// valid full export of the first three commits as a truncation counterexample.
type cutoverSource struct {
	dir, backup, clone    string
	tip                   gitraw.OID
	prefix                *bundle.Verified
	census                cutoverInventory
	sourceLock, cloneLock *os.File
}

func cutoverPlaintext(t *testing.T, inner string) *cutoverSource {
	t.Helper()
	ctx := t.Context()
	dir, prior := makeSource(t, inner)
	codec := bundle.Codec{Scratch: private(t), Limits: bundle.SyntheticLimits()}
	prefix, err := codec.Export(ctx, dir, gitraw.OID{}, prior)
	must(t, err)
	// The final tree omits the attachment. Recovery must still reproduce
	// the historical blob and its introduction and deletion transitions.
	must(t, os.Remove(filepath.Join(dir, "private-attachment.bin")))
	git(t, dir, "add", "--all")
	git(t, dir, "commit", "-q", "--no-gpg-sign", "-m", "E8 private deletion")
	tip, err := gitraw.ParseOID(prior.Format(), strings.TrimSpace(string(git(t, dir, "rev-parse", "HEAD"))))
	must(t, err)
	history := cutoverHistory(t, dir, tip.String())
	backup, clone := cutoverBackup(t, dir, tip)
	data, err := os.ReadFile(backup)
	must(t, err)
	inv := cutoverInventory{Endpoint: hash([]byte(dir)), Branch: "refs/heads/local", Tip: tip.String(),
		History: history, Backup: hash(data), RecoveryOwner: nonce(), DisclosureReview: hash([]byte("retain isolated backup and retire synthetic credentials"))}
	clear(data)
	for i := range inv.Writers {
		inv.Writers[i] = cutoverWriter{Owner: nonce(), Grant: hash([]byte(nonce())), Job: nonce(), Tip: inv.Tip}
	}
	return &cutoverSource{dir: dir, backup: backup, clone: clone, tip: tip, prefix: prefix, census: inv}
}

func (src *cutoverSource) intact(t *testing.T, report cutoverInventory) bool {
	t.Helper()
	if !src.census.settled(report) || !cutoverLocked(src.sourceLock, src.dir) || !cutoverLocked(src.cloneLock, src.clone) {
		return false
	}
	b, err := os.ReadFile(src.backup)
	defer clear(b)
	if err != nil || hash(b) != report.Backup {
		return false
	}
	for _, dir := range []string{src.dir, src.clone} {
		if string(git(t, dir, "symbolic-ref", "HEAD")) != report.Branch+"\n" ||
			string(git(t, dir, "for-each-ref", "--format=%(refname) %(objectname)")) != report.Branch+" "+report.Tip+"\n" ||
			cutoverHistory(t, dir, report.Tip) != report.History {
			return false
		}
	}
	return true
}

func (src *cutoverSource) freeze(t *testing.T, a cutoverAuthority, report cutoverInventory) error {
	t.Helper()
	s, err := a.read(t.Context())
	if err != nil || s.Phase != cutoverOld || s.Source != report || !src.intact(t, report) {
		return ErrTrust
	}
	next := s
	next.Phase = cutoverFrozen
	return a.advance(t.Context(), s, next)
}

func cutoverEmpty(ctx context.Context, r *Reader) bool {
	tx, err := localbare.Open(ctx, r.bare, r.dst, r.identity)
	if err != nil {
		return false
	}
	ad, err := tx.Advertise(ctx, r.dst)
	return err == nil && ad.Binding == r.dst && ad.VerifiedEmpty && ad.Refs == ""
}

func cutoverFull(v *bundle.Verified, source cutoverInventory, inner string) bool {
	if v == nil || v.OperationID() != "" {
		return false
	}
	r := v.Range()
	return r.Base == (gitraw.OID{}) && string(r.Format()) == inner && r.Tip.String() == source.Tip &&
		r.Length > 0 && r.Length <= min(1<<30, bundle.SyntheticLimits().PackageBytes)
}

func TestE8CutoverPlaintext(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	if os.Getenv("ENGRAM_TEST_NATIVE_CROSS") != "1" {
		t.Skip("requires explicit native laboratory opt-in")
	}
	for _, pair := range [][2]string{{"sha1", "sha256"}, {"sha256", "sha1"}} {
		t.Run(pair[0]+"-in-"+pair[1], func(t *testing.T) {
			ctx := t.Context()
			src := cutoverPlaintext(t, pair[0])
			a := cutoverAuthority{dir: private(t), slot: &witness{}}
			old := cutoverState{Phase: cutoverOld, Source: src.census}
			must(t, a.advance(ctx, cutoverState{}, old))

			// The authority inventories both writers independently of Git.
			// Even a self-consistent report with an outstanding transfer fails.
			src.cloneLock = cutoverLock(t, src.clone)
			src.sourceLock = src.cloneLock
			if src.freeze(t, a, src.census) == nil {
				t.Fatal("clone descriptor substituted for the source lock")
			}
			unlocked, err := os.Open(src.dir)
			must(t, err)
			src.sourceLock = unlocked
			if src.freeze(t, a, src.census) == nil {
				t.Fatal("an open descriptor alone fenced the source")
			}
			locked := cutoverLock(t, src.dir)
			if src.freeze(t, a, src.census) == nil {
				t.Fatal("borrowed another descriptor's lock on the same directory")
			}
			must(t, unlocked.Close())
			src.sourceLock = locked
			for _, mutate := range []func(*cutoverInventory){
				func(i *cutoverInventory) { i.Writers[1] = cutoverWriter{} },
				func(i *cutoverInventory) { i.Writers[1] = i.Writers[0] },
				func(i *cutoverInventory) { i.Writers[0].Grant = hash([]byte(nonce())) },
				func(i *cutoverInventory) { i.Writers[0].Job = "" },
				func(i *cutoverInventory) { i.Writers[1].LocalCommit = nonce() },
				func(i *cutoverInventory) { i.Writers[1].Transfer = nonce() },
				func(i *cutoverInventory) { i.Writers[1].Recovery = nonce() },
				func(i *cutoverInventory) { i.Writers[1].Tip = src.prefix.Range().Tip.String() },
				func(i *cutoverInventory) { i.Backup = "" },
				func(i *cutoverInventory) { i.RecoveryOwner = "" },
			} {
				bad := src.census
				mutate(&bad)
				if src.freeze(t, a, bad) == nil {
					t.Fatal("unaccounted source passed freeze")
				}
			}
			pending := src.census
			pending.Writers[0].Transfer = nonce()
			if pending.settled(pending) {
				t.Fatal("matching inventories concealed a pending operation")
			}
			// Use a fresh physical reservation and fresh authority keys. Replace
			// the helper's demonstration export with the dedicated backup clone.
			f := fixtureFor(t, pair[0], pair[1])
			f.addIndependentWriter(t)
			writers := [2]string{f.author.Grant.Recipient, f.additional.material.Grant.Recipient}
			target := f.cfg.Binding.Destination
			check := func(phase cutoverPhase) cutoverState { return a.check(t, phase, src.census, target, writers) }
			check(cutoverOld)
			must(t, src.freeze(t, a, src.census))
			frozen := check(cutoverFrozen)
			t.Logf("%s R · offline backup restored, two writers frozen, no pending operations", wire.Profile)
			f.origin = src.clone
			f.export, err = f.publisher.data.Export(ctx, src.clone, gitraw.OID{}, src.tip)
			must(t, err)
			if !cutoverEmpty(ctx, f.publisher) || cutoverFull(src.prefix, frozen.Source, pair[0]) ||
				!cutoverFull(f.export, frozen.Source, pair[0]) || !src.intact(t, frozen.Source) {
				t.Fatal("unsafe or truncated initial import")
			}
			full := f.export.Range()
			pub := f.publish(t) // A1 against absence, independent comparison, exact P1/D1 and restricted read-back.
			if cutoverEmpty(ctx, f.publisher) || pub.creation.Tip != frozen.Source.Tip || pub.release.Result.Binding != f.cfg.Binding {
				t.Fatal("missing initial publication")
			}
			admin := incrementAdministration(t, f, pub)
			baseline, err := admin.Read(ctx)
			must(t, err)
			seed := cutoverSeed{Physical: f.cfg.Identity, Head: pub.release.Result, A1: pub.creation.Authorization,
				Span: cutoverSpan(full), Operation: pub.creation.Operation, CreationReceipt: pub.receipt,
				Audit: pub.audit, Roster: membershipDigest("cutover policy", baseline.Active),
				Writers: writers, Verifier: f.member.Grant.Recipient, PolicyExpires: pub.release.PolicyExpires,
				Signers: [2]string{hash(f.writer.Public().(ed25519.PublicKey)), hash(f.additional.signing.Public().(ed25519.PublicKey))}}
			if !seed.covers(frozen.Source, full) || seed.covers(frozen.Source, src.prefix.Range()) ||
				baseline.Frozen() || baseline.Floor != seed.Head || baseline.Audit != seed.Audit || len(baseline.Active.Members) != 3 {
				t.Fatal("inconsistent signed seed or membership")
			}
			inspectOuter(t, f.publisher, seed.Head, []byte("E8 private deletion"), []byte(full.Digest), []byte(seed.Operation))
			// A plaintext source has no encrypted checkpoint. Use a distinct
			// restricted creation instruction bound to the entire cutover,
			// never a fabricated migration-final source for case X.
			order := issue(t, f.publisher.profile, evidence.Plan{Purpose: evidence.Instruction, Operation: nonce(),
				Subject: seed.Head, Scope: membershipDigest("cutover final", frozen.Source, seed), Expires: f.expires - 60,
				Verification: evidence.Verification{Phase: "creation", Authorization: seed.A1, PolicyExpires: seed.PolicyExpires}},
				"administrator", "verifier")
			staged := frozen
			staged.Phase, staged.Seed, staged.Plan, staged.Request = cutoverSeeded, seed, order.plan, order.raw
			must(t, a.advance(ctx, frozen, staged))
			// Drop acquisition artifacts before the independent verification.
			must(t, os.Remove(f.cfg.Scratch))
			f.publisher, f.export, pub = nil, nil, publication{}
			clear(f.admin)
			clear(f.custodian)
			staged = check(cutoverSeeded)
			if (cutoverVerifier{}).switchAuthority(t, a, src, src.census) == nil {
				t.Fatal("switched before independent verification")
			}
			if err := cutoverRecord(ctx, a, order, []byte(seed.CreationReceipt)); err == nil {
				t.Fatal("creation receipt activated migration")
			}
			// A genuine signature from the same verifier for an audit of
			// only the first three commits cannot release this full import.
			partial := signedElsewhere(t, order, membershipDigest("cutover prefix", cutoverSpan(src.prefix.Range())))
			other, err := partial.to.Receive(ctx, partial.plan, partial.raw, func(_ context.Context, p evidence.Plan) (evidence.Result, error) {
				return evidence.Result{Outcome: "verified", Actual: p.Subject, Audit: src.prefix.Range().Digest}, nil
			})
			must(t, err)
			must(t, partial.from.Record(ctx, partial.plan, other))
			if cutoverRecord(ctx, a, partial, other) == nil || cutoverRecord(ctx, a, order, other) == nil {
				t.Fatal("signed prefix receipt authorized cutover")
			}
			check(cutoverSeeded)
			t.Log("R · confirmed A1 and P1/D1, rejected a signed partial audit, source still authoritative")

			verified := cutoverVerify(t, a, staged, order, f.cfg, f.member, baseline, src.dir)
			check(cutoverVerified)
			t.Log("R · independent four-commit restoration and lost response reconciled, both routes frozen")
			// Recheck source inventory even after a successful signed response.
			if err := verified.switchAuthority(t, a, src, pending); err == nil {
				t.Fatal("late transfer escaped the freeze")
			}
			check(cutoverVerified)
			must(t, verified.switchAuthority(t, a, src, src.census))
			switched := check(cutoverSwitched)
			t.Log("R · independent comparison complete, authority switched with publication disabled")
			if err := a.advance(ctx, frozen, staged); err == nil {
				t.Fatal("stale controller rewound the authoritative destination")
			}
			check(cutoverSwitched)
			cutoverResume(t, a, switched, f, admin, check)
			if !src.intact(t, src.census) {
				t.Fatal("retained source or backup changed after switch")
			}
			t.Log("R · pilot child and second writer confirmed, original history and offline backup retained")
		})
	}
}
