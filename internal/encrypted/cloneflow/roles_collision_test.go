//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// Check both sides of the trust boundary. No invalid decision reaches an
// administrator signer. All negative verification inputs stay in memory.
func (l *membershipLab) membershipCollisions(t *testing.T, old Material, first, second ed25519.PrivateKey) {
	t.Helper()
	ctx, r, head := t.Context(), l.f.publisher, l.state.Floor
	codec, err := r.profile.Codec(r.age)
	must(t, err)
	var keys [][]byte
	defer func() {
		for _, key := range keys {
			clear(key)
		}
	}()
	h, active := l.membershipHistory(t, codec, &keys)
	former, err := r.age.Recipient(ctx, old.Identity)
	must(t, err)
	member := slices.IndexFunc(active.Members, func(m access.Member) bool { return hash([]byte(m.Recipient)) == l.applicant.Grant.Recipient })
	other := slices.IndexFunc(active.Members, func(m access.Member) bool { return hash([]byte(m.Recipient)) == l.f.member.Grant.Recipient })
	if member < 0 || other < 0 || member == other || active.Members[member].Role != access.Reader {
		t.Fatal("invalid demotion baseline")
	}
	parent := access.Parent{PolicyID: head.Policy, RecordID: head.Record, CommitID: head.Commit}
	reject := func(name string, alter func(*access.Directory)) {
		t.Helper()
		d := active
		d.Revision++
		d.Members = slices.Clone(active.Members)
		alter(&d)
		review := access.Review{Parent: parent, Proposed: d, FullHistoryApproved: true}
		// A missing proof alone would produce ErrReview. ErrHistory must
		// precede proof consumption, staging and both signatures.
		if a, err := h.Approve(ctx, parent, review, time.Now().Unix(), nil); !errors.Is(err, access.ErrHistory) || a != nil {
			t.Fatalf("historical collision reached approval for %s", name)
		}
	}
	reject("returning recipient", func(d *access.Directory) {
		d.Members = append(d.Members, access.Member{Role: access.Reader, Recipient: former})
	})
	reject("retired member as epoch", func(d *access.Directory) { d.Epoch++; d.Recipient = former })
	reject("historical epoch as member", func(d *access.Directory) {
		d.Members = append(d.Members, access.Member{Role: access.Reader, Recipient: l.genesis.epoch})
	})
	writer := func(index int, pub ed25519.PublicKey) func(*access.Directory) {
		return func(d *access.Directory) {
			d.Members[index].Role = access.Writer
			d.Members[index].WriterKey = hex.EncodeToString(pub)
		}
	}
	w1, w2 := first.Public().(ed25519.PublicKey), second.Public().(ed25519.PublicKey)
	reject("administrator as writer", writer(member, l.f.cfg.Root))
	reject("replaced signing key", writer(member, w1))
	reject("demoted signing key", writer(member, w2))
	reject("reassignment", writer(other, w1))

	// Even without D under the affected revisions, the historical writer
	// verifier must reject a resurrected or reassigned key in the last roster.
	admin, err := r.profile.VerifyAdmin(ctx, r.wirePin(), limits(), l.line)
	must(t, err)
	for _, collision := range []wire.Writer{{Member: l.applicant.Grant.Recipient, Key: w1}, {Member: l.f.member.Grant.Recipient, Key: w2}, {Member: l.applicant.Grant.Recipient, Key: l.f.cfg.Root}} {
		rosters := membershipWriters(h)
		rosters[head.Policy] = append(rosters[head.Policy], collision)
		if signed, err := admin.VerifyWriters(ctx, rosters); !errors.Is(err, wire.ErrRole) || signed != nil {
			t.Fatal("accepted a conflicting historical writer roster")
		}
	}

	// Model a conflicting protected retirement record on an independent
	// verifier. Replay authentic ciphertexts, including earlier directories
	// where these now absent fingerprints were used. Preserve the real log.
	cp := l.genesis.release.Result
	floor := wire.RestrictiveFloor{OID: cp.Commit, ID: cp.Record, PolicyID: cp.Policy, Sequence: cp.Sequence, Revision: cp.Revision, Epoch: cp.Epoch}
	for _, retired := range []access.Retirement{
		{Role: access.MemberKey, Epoch: cp.Epoch, Fingerprint: old.Grant.Recipient},
		{Role: access.WriterKey, Epoch: head.Epoch, Fingerprint: hash(w1)},
	} {
		key := l.observer.key
		key.Retired = append(slices.Clone(key.Retired), retired)
		if v, err := r.audit(ctx, l.line, floor, key, time.Now().Unix()); !errors.Is(err, ErrAudit) || !reflect.DeepEqual(v, verifiedLine{}) {
			t.Fatal("a later policy hid a retired key from the historical audit")
		}
	}
	_, got, err := l.observer.membershipRead(ctx, head)
	must(t, err)
	stored, err := l.j.Read(ctx)
	must(t, err)
	if got.Digest != l.state.Audit || !reflect.DeepEqual(stored, l.state) {
		t.Fatal("collision probes changed the verified line or protection state")
	}
}
