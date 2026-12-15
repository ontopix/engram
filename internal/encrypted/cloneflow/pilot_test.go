//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/install"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/managedread"
)

// Local S rehearsal only. A and B have separate signing keys, checkout
// locks, scratch space, invitations, acquisition, decision and data journals.
// The common policy is administered separately. C is a P1 reader whose
// new checkout joins only after D3. The fourth key is never enrolled.
// The receiver witness and protected slots are synthetic, in one process
// on one Mac. No service-wide freshness, second machine, migration,
// revocation, key rotation or external pilot is demonstrated here.
func TestPilotSharedHistory(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	ctx := t.Context()
	f := fixtureFor(t, "sha1", "sha256")
	f.expires = time.Now().Add(30 * time.Minute).Unix()
	f.addIndependentWriter(t)
	p := f.publish(t)
	base := p.release.Result
	admin := incrementAdministration(t, f, p)
	a := newReplayWriter(t, f, p, admin, additionalWriter{signing: f.writer, material: f.author}, "alpha")
	b := newReplayWriter(t, f, p, admin, *f.additional, "beta")
	const first = "Private alpha pilot change"
	const second = "Private beta pilot change"
	ta := a.accept(t, replayOwn, first)
	tb := b.accept(t, replayShared, second)
	alpha, beta := a.file(t, replayOwn), b.file(t, replayShared)
	left, right := pilotPrepare(t, a, base, ta), pilotPrepare(t, b, base, tb)
	won, lost := pilotRace(t, left, right)
	t.Log("Both encrypted writer handoffs reached the common parent. One conditional update succeeded.")
	d2, excluded, read := pilotSettle(t, won, lost)
	t.Log("Retained exposure, verified the terminal receipt and independently confirmed the competing child.")
	rebased := pilotIntegrate(t, lost.w, excluded, read)
	d3, latest := pilotSendSuffix(t, lost.w, won.w, excluded, rebased)
	if pilotIntegrate(t, won.w, d2, latest) != rebased || won.w.transfers.calls != 1 || lost.w.transfers.calls != 2 {
		t.Fatal("catch-up sent an additional update")
	}
	head := d3.Child.Head
	if head.Sequence != 5 || head.Revision != 1 || head.Epoch != 1 || head.Policy != base.Policy ||
		d2.Child.Writer == d3.Child.Writer || d2.Child.Operation == d3.Child.Operation {
		t.Fatal("unexpected encrypted history")
	}
	must(t, f.publisher.CheckHead(ctx, head))
	inspectOuter(t, f.publisher, head, []byte(first), []byte(second), []byte(d2.Child.Operation), []byte(d3.Child.Operation))
	t.Log("Replayed the excluded change, confirmed D3 and fast-forwarded the lagging writer without republishing.")

	third, reader := pilotReader(t, f, p, d2, d3)
	if third == a.order.destination || third == b.order.destination || a.acquisition.Dir == reader.Dir || b.acquisition.Dir == reader.Dir {
		t.Fatal("reader reused writer state")
	}
	want := []string{base.Tip, d2.Child.Head.Tip, d3.Child.Head.Tip}
	var reference *managedread.AcceptedAudit
	var observation clonejournal.Observation
	for _, site := range []struct {
		root string
		log  clonejournal.Journal
	}{
		{a.order.destination, a.acquisition}, {b.order.destination, b.acquisition}, {third, reader},
	} {
		checkClean(t, site.root, head.Tip)
		state, err := site.log.Read(ctx)
		must(t, err)
		store, err := managedread.Open(ctx, site.root)
		must(t, err)
		line, err := store.AuditAccepted(ctx)
		must(t, err)
		if state.Observed.Head != head || state.RefreshRequired || state.Receiving || len(state.Holds) != 0 || state.Conflict.Kind != "" ||
			line.Tip != head.Tip || !line.Raw.Complete || len(line.Raw.Findings) != 0 || line.Validation.Status != checker.StatusComplete ||
			len(line.Raw.Commits) != 5 || len(line.Audits) != 5 || len(line.Snapshots) != 5 {
			t.Fatal("incomplete final lineage or checkpoint")
		}
		for i, id := range want {
			if line.Raw.Commits[i+2].ID.String() != id {
				t.Fatal("missing or reordered inner range")
			}
		}
		if reference == nil {
			reference, observation = line, state.Observed
		} else {
			if observation.Digest != state.Observed.Digest || !reflect.DeepEqual(reference.Audits, line.Audits) ||
				!reflect.DeepEqual(reference.Validation, line.Validation) {
				t.Fatal("independent audits disagree")
			}
			// The losing writer may retain an unreachable original object.
			// Compare every reachable raw object, index entry and file byte.
			compareCheckouts(t, a.order.destination, site.root)
		}
	}
	if !bytes.Equal(a.file(t, replayOwn), alpha) || !bytes.Equal(a.file(t, replayShared), beta) {
		t.Fatal("a writer's own note was lost")
	}
	t.Logf("%s: three exact outer checkpoints, five inner commits and all reachable objects and bytes agree. Reader granted at P1, acquired after D3.", wire.Profile)
	pilotDenyFourth(t, f, p, head)
	must(t, f.publisher.CheckHead(ctx, head))
	t.Log("Unenrolled fourth key denied without an observation, installation or checkout.")
}

// Use only the independently invited reader and the original minimum.
// Its first acquisition must traverse A1, P1, D1, D2 and D3 from scratch.
func pilotReader(t *testing.T, f *fixture, p publication, d2, d3 datajournal.Attempt) (string, clonejournal.Journal) {
	t.Helper()
	ctx := t.Context()
	cfg := f.cfg
	cfg.Scratch = private(t)
	r, err := Open(ctx, cfg)
	must(t, err)
	dest := filepath.Join(private(t), "reader")
	key := f.member
	if key.Grant.Access != "reader" || !slices.Contains(p.creation.Recipients, key.Grant.Recipient) {
		t.Fatal("reader lacks the initial grant")
	}
	j, order, invite := inviteIncrement(t, &fixture{expires: f.expires}, r, p.release.Result, p.receipt, dest, "refs/heads/reader", key)
	seed, err := j.Read(ctx)
	must(t, err)
	if seed.Observed.At != 0 || !seed.RefreshRequired || seed.Installation.Attempt != "" {
		t.Fatal("reader inherited acquisition evidence")
	}
	s, got, err := r.Receive(ctx, j, seed.Generation, key, nil)
	must(t, err)
	if !exactObservation(s, got) || got.Checkpoint != d3.Child.Head || got.Data == nil ||
		got.Data.OperationID() != d3.Child.Operation || got.Data.Range().Base.String() != d2.Child.Head.Tip ||
		got.Data.Range().Tip.String() != d3.Child.Head.Tip {
		t.Fatal("late acquisition did not authenticate the complete extension")
	}
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		t.Fatal("reader destination was not fresh")
	}
	approved := install.Approval{Pin: j.Pin, Observed: s.Observed, Destination: dest, Attempt: nonce(),
		Operation: got.Data.OperationID(), Range: got.Data.Range(), Expires: order.expires}
	installed, err := install.Install(ctx, j, s.Generation, got.Data, approved, func(ctx context.Context) (install.Approval, error) {
		if e := r.Recheck(ctx, got, key, time.Now().Unix()); e != nil {
			return install.Approval{}, e
		}
		if _, e := order.match(r, j.Pin, invite); e != nil {
			return install.Approval{}, e
		}
		return install.Approval{Pin: j.Pin, Observed: s.Observed, Destination: order.destination, Attempt: approved.Attempt,
			Operation: got.Data.OperationID(), Range: got.Data.Range(), Expires: order.expires}, nil
	})
	must(t, err)
	if installed.Installation.CompletedAt == 0 || installed.Installation.Head != got.Checkpoint {
		t.Fatal("missing installation receipt")
	}
	return dest, j
}

// A fresh host tries its own unapproved identity and then the public grant
// of C with the wrong secret. Even possession of the actual ciphertext and
// a signed invitation addressed to C cannot open the policy keyring.
func pilotDenyFourth(t *testing.T, f *fixture, p publication, head evidence.Checkpoint) {
	t.Helper()
	ctx := t.Context()
	cfg := f.cfg
	cfg.Scratch = private(t)
	r, err := Open(ctx, cfg)
	must(t, err)
	key, recipient, err := r.age.Generate(ctx)
	must(t, err)
	defer clear(key)
	fp := hash([]byte(recipient))
	if slices.Contains(p.creation.Recipients, fp) {
		t.Fatal("negative key was enrolled")
	}
	ring := p.entries[1].Payloads["keys.age"]
	n, err := ageprovider.StanzaCount(ring)
	must(t, err)
	if n != 4 {
		t.Fatal("wrong initial recipient count")
	}
	membershipCannotOpen(t, r, ageprovider.Keyring, n, key, ring)
	dest := filepath.Join(private(t), "denied")
	borrowed := Material{Grant: f.member.Grant, Retired: slices.Clone(f.member.Retired), Identity: key}
	j, _, _ := inviteIncrement(t, &fixture{expires: f.expires}, r, p.release.Result, p.receipt, dest, "refs/heads/reader", borrowed)
	wrong := borrowed
	wrong.Grant.Recipient = fp
	for _, m := range []Material{wrong, borrowed} {
		before, e := j.Read(ctx)
		must(t, e)
		if _, got, e := r.Receive(ctx, j, before.Generation, m, nil); e == nil || got != (Result{}) {
			t.Fatal("unapproved identity acquired a range")
		}
		after, e := j.Read(ctx)
		must(t, e)
		if !after.RefreshRequired || after.Observed.At != 0 || after.Installation.Attempt != "" {
			t.Fatal("failed acquisition raised local authority")
		}
		if _, e := j.BeginInstall(ctx, after.Generation, nonce()); e == nil {
			t.Fatal("unapproved checkout allowed")
		}
		if _, e := os.Lstat(dest); !errors.Is(e, os.ErrNotExist) {
			t.Fatal("denied acquisition left a destination")
		}
	}
	must(t, r.CheckHead(ctx, head))
}
