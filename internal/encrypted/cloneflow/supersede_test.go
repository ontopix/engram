//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

// Probe the structural walk separately from the journal's pre-dispatch
// rejection. No invalid vector is signed or handed to the adapter.
func (c *supersedeChange) rejectTargets(t *testing.T) {
	t.Helper()
	r := c.f.publisher
	for _, target := range c.state.Discarded {
		rec, err := wire.ParseRecord(c.a.Record)
		must(t, err)
		rec.Target = target
		altered := c.a
		altered.Record, err = rec.MarshalText()
		must(t, err)
		oid, err := outergit.CommitID(gitraw.ObjectFormat(rec.Outer), rec.Parent, altered)
		must(t, err)
		line := append(c.line[:len(c.line):len(c.line)], outergit.Entry{ID: oid, Parent: rec.Parent, Envelope: altered})
		if _, e := r.profile.VerifyAdmin(t.Context(), r.wirePin(), limits(), line); !errors.Is(e, wire.ErrTarget) {
			t.Fatal("repeated target survived structural verification")
		}
	}
}

func (c *supersedeChange) finish(t *testing.T, env outergit.Envelope) string {
	t.Helper()
	ctx, r, s := t.Context(), c.f.publisher, c.state
	head := c.delivery.Policy
	c.send(t, env, false, false)
	inc := adminjournal.Inclusion{Attempt: c.release.Attempt, Parent: s.Pending, Head: head,
		Audit: membershipDigest("signed readback", s.Pending, head, c.intent.PolicyDigest)}
	var err error
	c.state, err = c.j.KeepPolicy(ctx, s.Generation, inc, membershipVerify(r, s, head, inc))
	must(t, err)
	c.reload(t)
	if c.state.Changes[len(c.run)].Denial != inc {
		t.Fatal("lost signed policy hold")
	}
	_, got, err := c.author.membershipRead(ctx, head)
	must(t, err)
	if got.Data.Range() != c.f.export.Range() || got.Data.OperationID() != c.genesis.creation.Operation ||
		got.Expires != c.proposed.Expires {
		t.Fatal("rotation changed the verified D1 range")
	}
	inc.Audit = got.Digest
	confirm := adminjournal.Confirmation{Inclusion: inc}
	s = c.state
	c.state, err = c.j.ConfirmPolicy(ctx, s.Generation, confirm, membershipVerify(r, s, head, confirm))
	must(t, err)
	s = c.state
	if !s.Frozen() || s.Floor != head || s.Audit != got.Digest || s.Pending != (evidence.Checkpoint{}) || c.f.writer != nil {
		t.Fatal("confirmation skipped the writer pause")
	}
	resume, err := c.observer.membershipCompare(ctx, t, c.release, head, got.Digest)
	must(t, err)
	c.state, err = c.j.Resume(ctx, s.Generation, resume, membershipVerify(r, s, head, resume))
	must(t, err)
	reopened, err := c.j.Read(ctx)
	must(t, err)
	stop := reopened.Stops[0]
	if !reflect.DeepEqual(reopened, c.state) || reopened.Generation != s.Generation+2 || reopened.Frozen() ||
		!reflect.DeepEqual(reopened.Active, c.proposed) || stop.Resume != resume || !slices.Equal(stop.ResumeAttempts, []adminjournal.Comparison{resume}) ||
		stop.ResumedAt != reopened.TimeFloor || stop.ResumedAt < resume.Observed || stop.ResumedAt >= resume.Expires ||
		reopened.Changes[len(c.run)].Confirmation != confirm {
		t.Fatal("missing verified resume receipt")
	}
	c.f.writer, c.pausedWriter = c.pausedWriter, nil
	return resume.Digest
}

// U: D1 -> A -> A' -> A” -> P2. Both rejected P transfers may
// disclose their own K[2]. Only the third K[2] can protect future data.
func TestSupersedeInterruptedPolicyRun(t *testing.T) {
	ctx := t.Context()
	f := fixtureFor(t, "sha1", "sha256")
	f.expires = time.Now().Add(45 * time.Minute).Unix()
	l := membershipStart(t, f, f.publish(t))
	l.membershipPause(t, true)
	var discarded, targets []string
	var keys [][]byte
	var retired []access.Retirement
	var closed []adminjournal.Change
	var receipt string
	for n := 0; n < 3; n++ {
		c, key, recipient := supersedeReview(t, l, discarded)
		if slices.Contains(discarded, recipient) || slices.Contains(targets, c.target) || len(c.proposed.Epochs) != 2 ||
			c.proposed.Epochs[0] != l.genesis.creation.EpochFingerprint || c.proposed.Epochs[1] != hash([]byte(recipient)) {
			t.Fatal("invalid epoch inventory")
		}
		c.rejectTargets(t)
		c.authorize(t)
		if l.state.Pending.Sequence != int64(4+n) || l.state.Pending.Epoch != 1 || l.state.Pending.Revision != 1 ||
			l.state.Pending.Target != c.target || !l.state.Frozen() {
			t.Fatal("wrong pending state")
		}
		env := c.prepare(t)
		if n == 2 {
			receipt = c.finish(t, env)
			break
		}
		receiver := c.send(t, env, false, true)
		c.closeRejected(t, receiver)
		inspectOuter(t, f.publisher, l.state.Pending, env.Payloads["keys.age"], env.Payloads["access.age"], env.Record)
		discarded = append(discarded, recipient)
		targets = append(targets, c.target)
		keys = append(keys, key)
		retired = append(retired, c.intent.OnAbandon...)
		closed = append(closed, l.state.Changes[n])
		if !slices.Equal(l.state.Discarded, targets) || !slices.Equal(l.state.Retired, retired) ||
			!reflect.DeepEqual(l.state.Changes, closed) || len(retired) != n+2 ||
			!slices.Contains(retired, access.Retirement{Role: access.MemberKey, Epoch: 2, Fingerprint: l.applicant.Grant.Recipient}) {
			t.Fatal("closure lost an abandoned identity, epoch key or target")
		}
		t.Logf("A #%d retained after rejected P and authenticated reconciliation", n+1)
	}
	s := l.state
	if s.Floor.Sequence != 7 || s.Floor.Epoch != 2 || s.Floor.Revision != 2 || s.Floor.Tip != l.genesis.release.Result.Tip ||
		!slices.Equal(s.Active.Members, s.Initial.Members) || s.Active.Recovery != s.Initial.Recovery || !slices.Equal(s.Retired, retired) ||
		!slices.Equal(s.Discarded, targets) || !reflect.DeepEqual(s.Changes[:2], closed) || len(s.Spent) != 4 ||
		!slices.Contains(s.Spent, s.Changes[0].Approval.Proofs[0].Nonce) || receipt == "" {
		t.Fatal("rotation lost obligations or changed the approved roster")
	}
	final := l.line[6].Payloads
	membershipCannotOpen(t, f.publisher, ageprovider.Keyring, 3, l.applicant.Identity, final["keys.age"])
	for _, key := range keys {
		membershipCannotOpen(t, f.publisher, ageprovider.SingleControl, 1, key, final["access.age"])
	}
	upload := publishFromInstallation(t, f.cfg, additionalWriter{signing: f.writer, material: f.author}, s.Floor, receipt, s.Floor, l.j, f.expires, false)
	next := upload.Receipt.Head
	before, err := l.observer.log.Read(ctx)
	must(t, err)
	var trail *auditTrail
	_, res, err := l.observer.reader.receive(ctx, l.observer.log, before.Generation, l.observer.key, nil, &trail)
	must(t, err)
	if next.Sequence != 8 || next.Policy != s.Floor.Record || next.Epoch != 2 || next.Tip == s.Floor.Tip ||
		res.Checkpoint != next || trail == nil || trail.epochKey != s.Active.Epochs[1] || len(trail.entries) != 8 ||
		!bytes.Equal(trail.entries[2].Record, l.genesis.entries[2].Record) || res.Data == nil || res.Data.Range().Base.String() != s.Floor.Tip {
		t.Fatal("new data was not audited under the final rotation")
	}
	data := trail.entries[7].Payloads["parts/00000000"]
	for _, key := range keys {
		membershipCannotOpen(t, f.publisher, ageprovider.Data, 1, key, data)
	}
	checkClean(t, f.origin, s.Floor.Tip)
	t.Log("verified A, A', A'', P2 and D2 with both abandoned K[2] candidates denied")
	l.rotateAfterUpload(t, upload, trail, res)
}
