//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/datapublish"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/journalstore"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/policychange"
)

// J uses deterministic receiver ordering after the real E6 dispatch gate.
// Both paths share a single administrative slot with the writer.
func TestRevocationRace(t *testing.T) {
	for _, order := range []string{"A-first", "D-first"} {
		t.Run(order, func(t *testing.T) {
			t.Setenv("PATH", "/usr/bin:/bin")
			ctx := t.Context()
			f := fixtureFor(t, "sha1", "sha256")
			f.expires = time.Now().Add(45 * time.Minute).Unix()
			dest := filepath.Join(private(t), "writer")
			must(t, os.Rename(f.origin, dest)) // retain the original directory lock
			f.origin = dest
			l := membershipStart(t, f, f.publish(t))
			admit := l.membershipReview(t, true)
			admit.membershipAuthorize(t, "")
			receipt := admit.membershipActivate(t, "")
			parent := l.state.Floor
			reader := membershipInvite(t, f.cfg, l.applicant, parent, receipt, f.expires-60)
			_, prior, err := reader.membershipRead(ctx, parent)
			must(t, err)
			if prior.Digest != l.state.Audit || parent.Epoch != 1 {
				t.Fatal("reader lacked the original approved history")
			}
			// Retain the reader's own K1 before revocation. The complete ring
			// and directory were authenticated by the preceding live receive.
			ring, err := reader.reader.age.Decrypt(ctx, ageprovider.Keyring, len(l.state.Active.Members)+1,
				reader.key.Identity, source(l.line[len(l.line)-1].Payloads["keys.age"]))
			must(t, err)
			defer clear(ring)
			_, tail, ok := bytes.Cut(ring, []byte("\nkey 1 "))
			old := bytes.TrimSuffix(tail, []byte("\n"))
			to, err := reader.reader.age.Recipient(ctx, old)
			must(t, err)
			if !ok || hash([]byte(to)) != l.state.Active.Epochs[0] {
				t.Fatal("unexpected old ring")
			}

			w, q := startRevocationUpload(t, l, receipt)
			cipher := q.ciphertext(t)
			base := pauseRevocation(t, l, w, q, order == "D-first")
			remove := l.reviewAfterPause(t, "remove", nil)
			if base.Checkpoint != l.state.Floor || base.Digest != l.state.Audit || remove.intent.Parent != base.Checkpoint ||
				!slices.Equal(remove.intent.Removed, []string{l.applicant.Grant.Recipient}) {
				t.Fatal("stale authorization or wrong revocation target")
			}
			remove.membershipAuthorize(t, "")
			a := l.state.Pending
			if a.Sequence != base.Checkpoint.Sequence+1 || a.Tip != base.Checkpoint.Tip || !l.state.Frozen() ||
				l.state.Floor != base.Checkpoint || l.state.Changes[1].ExposedAt != 0 || f.writer != nil {
				t.Fatal("A did not freeze the exact audited base")
			}
			if order == "A-first" {
				result, err := q.resolve(ctx)
				if !errors.Is(err, outergit.ErrChanged) || !result.Closed || result.CASAttempted || !q.consumed {
					t.Fatal("old data update advanced or missed the conditional rejection")
				}
				must(t, f.publisher.CheckHead(ctx, a))
				pending, err := q.log.Read(ctx)
				must(t, err)
				if pending.Last() != q.upload || pending.Last().Phase != datajournal.Unknown {
					t.Fatal("local rejection resolved or erased the exposed upload")
				}
			}
			if _, err := q.resolve(ctx); !errors.Is(err, ErrTrust) || q.calls != 1 {
				t.Fatal("receiver accepted a second delivery")
			}
			rotated, proof := activateRevocation(t, remove, base, w, q)
			if rotated.Epoch != 2 || rotated.Tip != base.Checkpoint.Tip || rotated.Sequence != a.Sequence+1 ||
				l.state.Frozen() || f.writer == nil || !slices.Equal(l.state.Active.Members, l.state.Initial.Members) {
				t.Fatal("verified rotation did not retain the winning data range")
			}
			membershipCannotOpen(t, reader.reader, ageprovider.Keyring, len(l.state.Active.Members)+1,
				reader.key.Identity, l.line[len(l.line)-1].Payloads["keys.age"])
			// Ref exclusion cannot erase an old upload. Even after rotation
			// the former reader can open the captured D and its exact bundle.
			plain, err := reader.reader.age.Decrypt(ctx, ageprovider.Data, 1, old, source(cipher))
			must(t, err)
			defer clear(plain)
			header, body, ok := bytes.Cut(plain, []byte("\n\n"))
			if !ok || !bytes.Contains(header, []byte("\noperation "+q.upload.Child.Operation+"\n")) ||
				hash(body) != q.upload.Child.Range.Digest || int64(len(body)) != q.upload.Child.Range.Length {
				t.Fatal("in-flight exposure did not match the journaled data")
			}
			checkClean(t, f.origin, q.upload.Child.Head.Tip)
			if order == "D-first" {
				done, err := q.log.Read(ctx)
				must(t, err)
				l.uploads = append(l.uploads, done.Last())
			}
			checkRevocationEpoch(t, l, rotated, proof, old, q.upload.Child)
		})
	}
}

func startRevocationUpload(t *testing.T, l *membershipLab, receipt string) (*incrementalWriter, *revocationReceiver) {
	t.Helper()
	ctx, f, base := t.Context(), l.f, l.state.Floor
	r := f.publisher
	acq, _, _ := inviteIncrement(t, f, r, base, receipt, f.origin, l.j.Branch, f.author)
	s, err := acq.Read(ctx)
	must(t, err)
	_, got, err := r.Receive(ctx, acq, s.Generation, f.author, nil)
	must(t, err)
	if got.Checkpoint != base || got.Digest != l.state.Audit {
		t.Fatal("writer on another line")
	}
	root, err := os.Stat(f.origin)
	must(t, err)
	h := &incrementHost{f: f, root: root, readAllowed: true, administration: l.j,
		pin: datajournal.Pin{Binding: base.Binding, Checkout: acq.Pin.Checkout, Branch: acq.Pin.Branch}}
	store, slot, err := journalstore.Data(private(t), &witness{})
	must(t, err)
	log := datajournal.Journal{Host: h, Pin: h.pin, Store: store, Anchor: slot}
	state, err := log.Create(ctx)
	must(t, err)
	pub, err := datapublish.Open(ctx, datapublish.Config{Binding: f.cfg.Binding, Root: f.cfg.Root, PointHelper: f.cfg.PointHelper,
		PointPin: f.cfg.PointPin, AgeDir: f.cfg.AgeDir, Bundle: r.data, Limits: limits(), Now: h.Now})
	must(t, err)
	w := &incrementalWriter{reader: r, acquisition: acq, decisions: newDecisionJournal(t, h, log, acq), member: f.author, writer: l.writer, publisher: pub}
	tip := incrementSource(t, f, "Private data already in flight before revocation")
	req, export := h.authorize(t, w, base, tip)
	state, draft, err := w.prepare(ctx, state.Generation, req, export)
	must(t, err)
	q := queueRevocationData(t, l, w, state, draft)
	w.sign = nil
	return w, q
}

func (q *revocationReceiver) transferInventory(genesis string, prior []outergit.Evidence, upload datajournal.Attempt, signature []byte) string {
	return membershipDigest("accounted uploads", genesis, prior, upload, hash(q.pack), q.peer, signature)
}

func pauseRevocation(t *testing.T, l *membershipLab, w *incrementalWriter, q *revocationReceiver, dataFirst bool) Result {
	t.Helper()
	ctx, s, r := t.Context(), l.state, l.f.publisher
	a := q.upload
	stop := adminjournal.Freeze{ID: nonce(), Parent: s.Floor, Scope: membershipDigest("revoke reader", s.Floor, l.applicant.Grant, a.Attempt)}
	s, err := l.j.Freeze(ctx, s.Generation, stop, membershipVerify(r, s, s.Floor, stop))
	must(t, err)
	if !s.Frozen() || w.decisions.Data.Host.(*incrementHost).checkAdministration(ctx) == nil ||
		len(l.f.writer) != ed25519.PrivateKeySize || !l.writer.Equal(l.f.writer.Public()) {
		t.Fatal("writer shutdown did not enforce the shared freeze")
	}
	l.pausedWriter, l.f.writer = l.f.writer, nil
	pause := adminjournal.Pause{Freeze: stop.ID, Head: s.Floor, Audit: s.Audit,
		Writers: membershipDigest("signers disabled", s.Active.Members),
		Fence:   membershipDigest("exclusive shutdown", stop, l.j.Branch, q.handle, a.Authority.Grant)}
	var inclusion datajournal.Receipt
	var barrierErr error
	tryPause := func(p adminjournal.Pause, signature []byte) (adminjournal.State, error) {
		barrierErr = nil
		data, err := q.log.Read(ctx)
		must(t, err)
		p.Transfers = q.transferInventory(l.genesis.receipt, l.transfers, data.Last(), signature)
		m := policychange.Mandate{Attempt: nonce(), Scope: membershipDigest("verify shutdown", p), Expires: l.f.expires - 60}
		agreement, err := l.observer.membershipCompare(ctx, t, m, p.Head, p.Audit)
		must(t, err)
		p.Fence = membershipDigest("verified shutdown", p.Fence, agreement)
		return l.j.Pause(ctx, s.Generation, p, func(ctx context.Context, before adminjournal.State, got adminjournal.Pause) error {
			if err := membershipVerify(r, s, p.Head, p)(ctx, before, got); err != nil {
				return err
			}
			current, err := q.log.Read(ctx)
			last := current.Last()
			if err != nil || last != data.Last() || last.Intent != a.Intent || last.Dispatch != a.Dispatch || !l.membershipFenced(before) ||
				agreement.Head != p.Head || agreement.Observed < before.Stops[len(before.Stops)-1].FrozenAt || agreement.Expires <= before.TimeFloor {
				return ErrTrust
			}
			if last == a && last.Phase == datajournal.Unknown && !q.consumed && p.Head == a.View.Head && p.Audit == a.View.Audit {
				barrierErr = q.verifyFence(ctx, r, signature)
				return barrierErr
			}
			if last.Phase != datajournal.Confirmed || !q.consumed || p.Head != a.Child.Head || last.Receipt != inclusion {
				return ErrTrust
			}
			return nil
		})
	}
	// Even independent agreement on the old parent cannot settle an
	// outstanding upload. Require rejection specifically at the fence check.
	rejectPause := func(signature []byte) {
		if _, e := tryPause(pause, signature); !errors.Is(e, adminjournal.ErrInvalid) || barrierErr == nil {
			t.Fatal("unsettled upload bypassed receiver authentication")
		}
		s, err = l.j.Read(ctx)
		must(t, err)
		if !s.Frozen() || s.Stops[len(s.Stops)-1].PausedAt != 0 || !l.membershipFenced(s) || s.Floor != a.View.Head {
			t.Fatal("interruption lost the freeze")
		}
	}
	rejectPause(nil)
	if dataFirst {
		out, e := q.resolve(ctx)
		must(t, e)
		if !out.Closed || !out.CASAttempted {
			t.Fatal("D did not win the conditional update")
		}
		current, e := q.log.Read(ctx)
		must(t, e)
		resolved, e := w.reconcile(ctx, current.Generation, a.Attempt)
		must(t, e)
		last := resolved.Last()
		if last.Phase != datajournal.Confirmed || last.Dispatch != a.Dispatch || last.Receipt.Child != a.Child ||
			last.Receipt.Occurrences != 1 || last.Receipt.Head != a.Child.Head {
			t.Fatal("winning D lacks exact inclusion")
		}
		pause.Head = a.Child.Head
	} else {
		q.fence(t, r)
		// A genuine signature by the same receiver for a different handle.
		other := *q
		other.handle = hash([]byte(nonce()))
		rejectPause(ed25519.Sign(q.key, []byte(other.fenceBody())))
	}
	prior, err := l.author.log.Read(ctx)
	must(t, err)
	var trail *auditTrail
	state, got, err := l.author.reader.receive(ctx, l.author.log, prior.Generation, l.author.key, nil, &trail)
	must(t, err)
	if !exactObservation(state, got) || got.Checkpoint != pause.Head || trail == nil || trail.epochKey != a.View.EpochKey ||
		trail.activeWriter != a.View.Writer || len(trail.entries) != int(pause.Head.Sequence) {
		t.Fatal("missing administrative audit")
	}
	if dataFirst {
		receipt, e := trail.receipt(a.Intent, got)
		must(t, e)
		if receipt.Parent != s.Floor || receipt.Child != a.Child || receipt.Occurrences != 1 || got.Digest == s.Audit {
			t.Fatal("independent audit missed the winning D")
		}
		inclusion = receipt
	} else if got.Digest != s.Audit || got.Data.OperationID() != l.genesis.creation.Operation {
		t.Fatal("D advanced before A")
	}
	l.line = trail.entries
	pause.Audit = got.Digest
	l.state, err = tryPause(pause, q.signature)
	must(t, err)
	if l.state.Floor != got.Checkpoint || l.state.Audit != got.Digest || !l.state.Frozen() {
		t.Fatal("pause lost audited data floor")
	}
	return got
}

// Reuse the same enrolled publication and independent receive path as
// TestMembershipAdmissionAndRemoval. This D starts at the winning inner tip.
func checkRevocationEpoch(t *testing.T, l *membershipLab, head evidence.Checkpoint, proof string, old []byte, exposed datajournal.Child) {
	t.Helper()
	ctx, f := t.Context(), l.f
	upload := publishFromInstallation(t, f.cfg, additionalWriter{signing: f.writer, material: f.author}, head, proof, head, l.j, f.expires, false)
	next := upload.Receipt.Head
	before, err := l.observer.log.Read(ctx)
	must(t, err)
	var trail *auditTrail
	_, got, err := l.observer.reader.receive(ctx, l.observer.log, before.Generation, l.observer.key, nil, &trail)
	must(t, err)
	if got.Checkpoint != next || next.Epoch != 2 || next.Policy != head.Policy || next.Sequence != head.Sequence+1 ||
		got.Data == nil || got.Data.Range().Base.String() != head.Tip || got.Data.OperationID() == exposed.Operation ||
		trail == nil || trail.epochKey != l.state.Active.Epochs[1] || len(trail.entries) != int(next.Sequence) {
		t.Fatal("new data was not freshly authenticated under K2")
	}
	entry := trail.entries[len(trail.entries)-1]
	if entry.Parent != head.Commit || len(entry.Payloads) != 1 {
		t.Fatal("unexpected new D")
	}
	membershipCannotOpen(t, l.observer.reader, ageprovider.Data, 1, old, entry.Payloads["parts/00000000"])
	if head.Tip == exposed.Head.Tip {
		l.rotateAfterUpload(t, upload, trail, got)
	}
}
