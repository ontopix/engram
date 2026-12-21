//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// Capture the actual inventory at handoff, including a rejected transfer.
// The real localbare receiver validates the full closure and pack checksum.
type membershipTransport struct {
	outergit.Transport
	corrupt         bool
	calls           int
	objects         uint32
	rejected        error
	afterAcceptance func()
}

func (m *membershipTransport) CompareAndSwap(ctx context.Context, u outergit.Update, pack io.Reader) (outergit.LocalResult, error) {
	m.calls++
	in, ok := pack.(*bytes.Reader)
	if !ok || in.Len() < 12 {
		return outergit.LocalResult{}, ErrTrust
	}
	var header [12]byte
	if _, err := in.ReadAt(header[:], 0); err != nil || string(header[:4]) != "PACK" {
		return outergit.LocalResult{}, ErrTrust
	}
	m.objects = binary.BigEndian.Uint32(header[8:])
	if m.corrupt {
		raw, err := io.ReadAll(in)
		if err != nil {
			return outergit.LocalResult{}, err
		}
		raw[len(raw)-1] ^= 1
		pack = bytes.NewReader(raw)
	}
	out, err := m.Transport.CompareAndSwap(ctx, u, pack)
	if err == nil && out.CASAttempted && m.afterAcceptance != nil {
		m.afterAcceptance()
	}
	m.rejected = err
	return out, err
}

// The same verifier authenticates prior and accepted bytes at any time.
// Only the local handoff checks authority to start a new transfer.
func (c *membershipChange) membershipSigned(ctx context.Context, b outergit.Binding, line []outergit.Entry, parent, head evidence.Checkpoint) (*wire.SignedHistory, error) {
	r := c.f.publisher
	if b != r.dst || len(c.line) < 3 || len(line) < len(c.line) || len(line) > len(c.line)+1 ||
		parent.Tip != c.state.Floor.Tip || head.Tip != parent.Tip || !reflect.DeepEqual(line[2], c.genesis.entries[2]) {
		return nil, ErrTrust
	}
	// A data child may have won the race before shutdown. The reviewed
	// prefix fixes the last data ID for both authorization and policy.
	lastData := c.genesis.release.Result.Record
	for i, prior := range c.line {
		if prior.ID != line[i].ID {
			return nil, ErrChanged
		}
		if i > 2 && prior.Kind == outergit.Data {
			id, err := wire.RecordID(prior.Record, prior.Signature)
			if err != nil {
				return nil, err
			}
			lastData = id
		}
	}
	admin, err := r.profile.VerifyAdmin(ctx, r.wirePin(), limits(), line)
	if err != nil {
		return nil, err
	}
	// Historical data keeps its authenticated roster. Only the exact new
	// P can use the writer set from this independently reviewed decision.
	roster := c.writers
	if len(line) > len(c.line) && head.Record == head.Policy {
		if head != c.delivery.Policy || head.Record != c.signedP {
			return nil, ErrTrust
		}
		roster = maps.Clone(roster)
		roster[head.Record] = c.nextWriters
	}
	signed, err := admin.VerifyWriters(ctx, roster)
	if err != nil {
		return nil, err
	}
	want := parent
	if len(line) > len(c.line) {
		want = head
	}
	got := signed.Head()
	if got.OID != want.Commit || got.ID != want.Record || got.PolicyID != want.Policy || got.Sequence != want.Sequence ||
		got.Revision != want.Revision || got.Epoch != want.Epoch || got.Target != want.Target || got.Deadline != want.Deadline ||
		got.DataID != lastData || got.Frozen != (want.Target != "") {
		return nil, ErrAudit
	}
	return signed, nil
}

// Sample the protected clock and check both mandates after all endpoint and
// journal I/O. A late refusal cannot retract the earlier exposure decision.
func (c *membershipChange) membershipDispatch(ctx context.Context, want, got outergit.Update, parent evidence.Checkpoint, fault string) error {
	if got != want || c.f.publisher.CheckHead(ctx, parent) != nil {
		return ErrTrust
	}
	policy := got.Kind == outergit.Policy
	s, err := c.j.Read(ctx)
	if err != nil || !reflect.DeepEqual(s, c.state) {
		return ErrTrust
	}
	last := s.Changes[len(s.Changes)-1]
	if policy {
		if last.ExposedAt == 0 || last.Exposure != c.exposure || last.Release.Result != c.delivery.Policy ||
			last.Release.Attempt != membershipAttempt(c.release, c.delivery.Policy) || got.Tip != last.Release.Result.Commit ||
			last.DeniedAt != 0 || last.ClosedAt != 0 || last.ConfirmedAt != 0 {
			return ErrTrust
		}
	} else {
		if got.Tip != last.Approval.Authorization.Commit || last.DispatchedAt != 0 || last.ExposedAt != 0 {
			return ErrTrust
		}
		d := adminjournal.Dispatch{Attempt: c.intent.Attempt, Evidence: membershipDigest("payload-free A", got, c.intent)}
		c.state, err = c.j.DispatchAuthorization(ctx, s.Generation, d, membershipVerify(c.f.publisher, s, parent, d))
		if err != nil {
			return err
		}
	}
	switch fault {
	case "expire-A":
		c.j.Now = func(context.Context) (int64, error) { return c.proofs[0].Expires, nil }
	case "expire-P":
		c.j.Now = func(context.Context) (int64, error) { return c.release.Expires, nil }
	case "withdraw":
		c.withdrawn = true
	}
	return c.membershipAuthority(ctx, policy)
}

func (c *membershipChange) membershipSend(t *testing.T, parent, head evidence.Checkpoint, env outergit.Envelope, fault string) bool {
	t.Helper()
	ctx, r := t.Context(), c.f.publisher
	tx, err := localbare.Open(ctx, r.bare, r.dst, r.identity)
	must(t, err)
	watch := &membershipTransport{Transport: tx, corrupt: fault == "reject-P"}
	late := fault == "late-readback"
	if late {
		watch.afterAcceptance = func() { c.j.Now = func(context.Context) (int64, error) { return c.deadline, nil } }
	}
	client := outergit.Client{Binding: r.dst, Transport: watch, Verify: func(ctx context.Context, b outergit.Binding, line []outergit.Entry) error {
		_, e := c.membershipSigned(ctx, b, line, parent, head)
		return e
	}}
	line := append(c.line[:len(c.line):len(c.line)], outergit.Entry{ID: head.Commit, Parent: parent.Commit, Envelope: env})
	local, err := c.membershipSigned(ctx, r.dst, line, parent, head)
	must(t, err)
	dispatch := wire.Dispatch{Parent: parent.Commit, Previous: parent.Record, Now: func() (time.Time, error) {
		at, e := c.j.Now(ctx)
		if e != nil || at < c.state.TimeFloor {
			return time.Time{}, adminjournal.ErrTime
		}
		return time.Unix(at, 0), nil
	}}
	want := outergit.Update{Binding: r.dst, Expected: parent.Commit, Tip: head.Commit, Kind: env.Kind}
	var gate error
	sent, err := client.Advance(ctx, parent.Commit, func(ctx context.Context, u outergit.Update) error {
		if gate = local.CheckDispatch(dispatch); gate != nil {
			return gate
		}
		gate = c.membershipDispatch(ctx, want, u, parent, fault)
		return gate
	}, env)
	if sent.Update != want || sent.PairAttempted() || watch.calls > 1 || watch.calls == 1 && watch.objects != uint32(4+len(env.Payloads)) {
		t.Fatal("unexpected transfer identity, count or inventory")
	}
	if late && !errors.Is(local.CheckDispatch(dispatch), wire.ErrDeadline) {
		t.Fatal("readback was not after the deadline")
	}
	if fault != "" && !late {
		if watch.corrupt {
			if gate != nil || !errors.Is(err, outergit.ErrUncertain) || watch.calls != 1 || !errors.Is(watch.rejected, outergit.ErrInvalid) ||
				sent.Dispatch != outergit.TransferPossible || !sent.Local.Closed || sent.Local.CASAttempted || sent.ExactReadback {
				t.Fatal("rejected policy escaped quarantine or was retried")
			}
		} else {
			var reason error = adminjournal.ErrTime
			if fault == "withdraw" {
				reason = ErrTrust
			}
			if !errors.Is(err, outergit.ErrBlocked) || !errors.Is(gate, reason) || sent.Dispatch != outergit.BeforeHandoff || watch.calls != 0 {
				t.Fatal("stale dispatch authority reached the transport")
			}
		}
		must(t, r.CheckHead(ctx, parent))
		return false
	}
	must(t, err)
	if watch.calls != 1 || sent.Dispatch != outergit.TransferPossible || !sent.ExactReadback || !sent.Local.CASAttempted || !sent.Local.Closed {
		t.Fatal("missing single conditional transfer and read-back")
	}
	c.line = append(c.line, outergit.Entry{ID: head.Commit, Parent: parent.Commit, Envelope: env})
	c.transfers = append(c.transfers, sent)
	return true
}

// An accepted release can be learned after its authorization deadline.
// Retain exact inclusion and exposure. Never use late read-back to
// authorize another handoff or to remove the freeze.
func TestMembershipHistoricalReadback(t *testing.T) {
	f := fixtureFor(t, "sha1", "sha256")
	l := membershipStart(t, f, f.publish(t))
	c := l.membershipReview(t, true)
	c.membershipAuthorize(t, "")
	env := c.membershipPrepare(t)
	parent, head := l.state.Pending, c.delivery.Policy
	if !c.membershipSend(t, parent, head, env, "late-readback") {
		t.Fatal("lost late inclusion")
	}
	s := l.state
	inc := adminjournal.Inclusion{Attempt: c.release.Attempt, Parent: parent, Head: head, Audit: membershipDigest("signed readback", parent, head, c.intent.PolicyDigest)}
	retained, err := l.j.KeepPolicy(t.Context(), s.Generation, inc, membershipVerify(f.publisher, s, head, inc))
	must(t, err)
	change := retained.Changes[len(retained.Changes)-1]
	if retained.TimeFloor < c.deadline || !retained.Frozen() || change.Denial != inc || change.ExposedAt == 0 || change.ConfirmedAt != 0 || retained.Floor != s.Floor {
		t.Fatal("historical inclusion changed live authority or lost exposure")
	}
}
