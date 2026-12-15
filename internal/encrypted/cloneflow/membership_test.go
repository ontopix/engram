//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

func membershipCannotOpen(t *testing.T, r *Reader, kind ageprovider.FileKind, n int, id, encrypted []byte) {
	t.Helper()
	raw, err := r.age.Decrypt(t.Context(), kind, n, id, source(encrypted))
	defer clear(raw)
	if !errors.Is(err, ageprovider.ErrAuthentication) || len(raw) != 0 {
		t.Fatal("expected an authenticated decryption failure")
	}
}

// Start the reader with just its key, operator pins and signed invitation.
// The moved E4 source is used only as a byte oracle after Receive completes.
func (l *membershipLab) membershipAcquire(t *testing.T, receipt string) membershipClient {
	t.Helper()
	oracle := filepath.Join(private(t), "oracle")
	must(t, os.Rename(l.f.origin, oracle))
	return l.membershipCheckHistory(t, receipt, oracle)
}

func (l *membershipLab) membershipCheckHistory(t *testing.T, receipt, oracle string) membershipClient {
	t.Helper()
	ctx, head := t.Context(), l.state.Floor
	reader := membershipInvite(t, l.f.cfg, l.applicant, head, receipt, l.f.expires-60)
	_, got, err := reader.membershipRead(ctx, head)
	must(t, err)
	if got.Digest != l.state.Audit || got.Data.OperationID() != l.genesis.creation.Operation || got.Data.Range() != l.f.export.Range() ||
		got.Data.Range().Base != (gitraw.OID{}) || got.Expires != l.state.Active.Expires {
		t.Fatal("new reader did not recover the complete original range")
	}
	ids := strings.Fields(string(git(t, oracle, "rev-list", "--objects", "--no-object-names", "HEAD")))
	commits := 0
	for _, id := range ids {
		oid, err := gitraw.ParseOID(gitraw.ObjectFormat(head.Inner), id)
		must(t, err)
		obj, err := got.Data.ReadObject(ctx, oid)
		must(t, err)
		if obj.Type == gitraw.TypeCommit {
			commits++
		}
		if obj.OID != oid || !bytes.Equal(obj.Data, git(t, oracle, "cat-file", string(obj.Type), id)) {
			t.Fatal("recovered object differs from the original history")
		}
	}
	if commits != 3 {
		t.Fatal("incomplete inner history")
	}
	return reader
}

func membershipDenied(t *testing.T, c membershipClient, cfg Config, previous clonejournal.Observation, a, p evidence.Checkpoint) {
	t.Helper()
	ctx := t.Context()
	want := []wire.Restriction{membershipHold(a), membershipHold(p)}
	for range 2 {
		cfg.Scratch = private(t)
		reader, err := Open(ctx, cfg)
		must(t, err)
		before, err := c.log.Read(ctx)
		must(t, err)
		_, got, err := reader.Receive(ctx, c.log, before.Generation, c.key, nil)
		if !errors.Is(err, clonejournal.ErrInvalid) || got != (Result{}) {
			t.Fatal("removed reader received a result or unexpected failure")
		}
		s, err := c.log.Read(ctx)
		must(t, err)
		if s.Generation <= before.Generation || !s.RefreshRequired || s.Receiving || s.Pending != (clonejournal.PendingAudit{}) ||
			s.Observed != previous || s.Receipt != "" || !slices.Equal(s.Holds, want) || s.Installation.Attempt != "" {
			t.Fatal("denied refresh advanced the floor or dropped signed restrictions")
		}
		if _, err := c.log.BeginInstall(ctx, s.Generation, nonce()); !errors.Is(err, clonejournal.ErrBlocked) {
			t.Fatal("stale observation permitted installation after denial")
		}
	}
}

func TestMembershipAdmissionAndRemoval(t *testing.T) {
	f := fixtureFor(t, "sha1", "sha256")
	p := f.publish(t)
	l := membershipStart(t, f, p)
	membershipCannotOpen(t, f.publisher, ageprovider.Keyring, 3, l.applicant.Identity, p.entries[1].Payloads["keys.age"])
	admit := l.membershipReview(t, true)
	admit.membershipAuthorize(t, "")
	receipt := admit.membershipActivate(t, "")
	p2 := l.state.Floor
	if p2.Sequence != 5 || p2.Revision != 2 || p2.Epoch != 1 || p2.Tip != p.release.Result.Tip ||
		!slices.Equal(l.state.Active.Epochs, l.state.Initial.Epochs) || len(l.state.Active.Members) != 3 ||
		!slices.Equal(l.state.Spent, append(slices.Clone(f.spent), admit.proofs[0].Nonce)) || receipt == "" {
		t.Fatal("admission rotated, changed data or lost its proof")
	}
	reader := l.membershipAcquire(t, receipt)
	t.Log("P2 admitted a new reader to the original D1 history")
	first := l.state.Changes[0]

	remove := l.membershipReview(t, false)
	remove.membershipAuthorize(t, "")
	a3 := l.state.Pending
	held, _, err := reader.membershipRead(t.Context(), a3)
	must(t, err)
	if held.Observed.Head != p2 || held.Pending.Digest != l.state.Changes[1].Authorization.Audit {
		t.Fatal("pending removal did not freeze the admitted reader")
	}
	rotationReceipt := remove.membershipActivate(t, "")
	p3 := l.state.Floor
	if p3.Sequence != 7 || p3.Revision != 3 || p3.Epoch != 2 || p3.Tip != p2.Tip || len(l.transfers) != 4 ||
		!reflect.DeepEqual(l.state.Changes[0], first) || !slices.Equal(l.state.Active.Members, l.state.Initial.Members) ||
		l.state.Active.Recovery != l.state.Initial.Recovery || len(l.state.Active.Epochs) != 2 ||
		l.state.Active.Epochs[0] != p.creation.EpochFingerprint || l.state.Active.Epochs[1] == p.creation.EpochFingerprint ||
		!slices.Equal(remove.intent.Removed, []string{reader.key.Grant.Recipient}) {
		t.Fatal("rotation lost history or changed the wrong recipients")
	}
	membershipCannotOpen(t, reader.reader, ageprovider.Keyring, 3, reader.key.Identity, l.line[6].Payloads["keys.age"])
	membershipDenied(t, reader, f.cfg, held.Observed, a3, p3)
	// Reconcile the actual P3 roster and both epochs with the original
	// approval. K[1] remains historical, but cannot open the new directory.
	codec, err := f.publisher.profile.Codec(f.publisher.age)
	must(t, err)
	var epochs [][]byte
	defer func() {
		for _, key := range epochs {
			clear(key)
		}
	}()
	l.membershipHistory(t, codec, &epochs)
	if len(epochs) != 2 || bytes.Equal(epochs[0], epochs[1]) {
		t.Fatal("rotation did not retain two independent epochs")
	}
	membershipCannotOpen(t, f.publisher, ageprovider.SingleControl, 1, epochs[0], l.line[6].Payloads["access.age"])
	for _, client := range []membershipClient{l.author, l.observer} {
		s, err := client.log.Read(t.Context())
		must(t, err)
		if s.Observed.Head != p3 || s.Observed.Digest != l.state.Audit || s.RefreshRequired || len(s.Holds) != 0 {
			t.Fatal("remaining member lacks the verified rotation receipt")
		}
	}

	// Publish the first actual data after the rotation. The removed
	// member may still hold K[1]. It must fail on the new D itself.
	next := publishRestored(t, f.cfg, additionalWriter{signing: f.writer, material: f.author}, p3, rotationReceipt, p3, l.j, f.expires)
	if next.Sequence != p3.Sequence+1 || next.Tip == p3.Tip || next.Policy != p3.Policy || next.Epoch != 2 {
		t.Fatal("post-rotation publication used the wrong parent")
	}
	before, err := l.observer.log.Read(t.Context())
	must(t, err)
	var trace *auditTrail
	_, result, err := l.observer.reader.receive(t.Context(), l.observer.log, before.Generation, l.observer.key, nil, &trace)
	must(t, err)
	if result.Checkpoint != next || result.Data == nil || result.Data.Range().Base.String() != p3.Tip || trace == nil ||
		int64(len(trace.entries)) != next.Sequence || trace.epochKey != l.state.Active.Epochs[1] {
		t.Fatal("remaining reader missed the first post-rotation increment")
	}
	entry := trace.entries[len(trace.entries)-1]
	if len(entry.Payloads) != 1 {
		t.Fatal("expected a single small data part")
	}
	cipher := entry.Payloads["parts/00000000"]
	membershipCannotOpen(t, reader.reader, ageprovider.Data, 1, epochs[0], cipher)
	plain, err := f.publisher.age.Decrypt(t.Context(), ageprovider.Data, 1, epochs[1], source(cipher))
	must(t, err)
	clear(plain)
	membershipDenied(t, reader, f.cfg, held.Observed, a3, p3)
}

func TestMembershipDispatchRefusals(t *testing.T) {
	for _, fault := range []string{"expire-A", "expire-P", "withdraw", "reject-P"} {
		t.Run(fault, func(t *testing.T) {
			f := fixtureFor(t, "sha256", "sha1")
			l := membershipStart(t, f, f.publish(t))
			c := l.membershipReview(t, true)
			if fault == "expire-A" {
				c.membershipAuthorize(t, fault)
			} else {
				c.membershipAuthorize(t, "")
				if receipt := c.membershipActivate(t, fault); receipt != "" {
					t.Fatal("failed transfer issued an invitation receipt")
				}
			}
			s, err := l.j.Read(t.Context())
			must(t, err)
			last := s.Changes[0]
			if !s.Frozen() || f.writer != nil || l.pausedWriter == nil || s.Floor != l.genesis.release.Result ||
				last.DispatchedAt == 0 || last.ConfirmedAt != 0 || last.ClosedAt != 0 ||
				last.DeniedAt != 0 || !slices.Equal(s.Spent, append(slices.Clone(f.spent), c.proofs[0].Nonce)) {
				t.Fatal("refusal lost the fence, disposition or proof")
			}
			if fault == "expire-A" {
				if s.Pending.Sequence != 0 || last.AuthorizedAt != 0 || last.ExposedAt != 0 {
					t.Fatal("withheld A became effective")
				}
				return
			}
			reader, err := l.author.log.Read(t.Context())
			must(t, err)
			if s.Pending != c.intent.Authorization || last.ExposedAt == 0 || last.Exposure != c.exposure || last.Release.Result != c.delivery.Policy ||
				reader.Pending.Head != s.Pending || len(reader.Holds) != 1 || reader.Holds[0] != membershipHold(s.Pending) {
				t.Fatal("failed P handoff lost exposure or pending A")
			}
		})
	}
}
