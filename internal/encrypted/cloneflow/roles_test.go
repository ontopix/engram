//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/datapublish"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
)

// Exercise the same activation gates for every revision. Compare the spent
// ledger with the preceding generation, including the three genesis proofs.
func (l *membershipLab) membershipRoleStep(t *testing.T, action string, key ed25519.PrivateKey) string {
	t.Helper()
	before := l.state
	transfers := len(l.transfers)
	parent := before.Floor
	c := l.membershipReviewFor(t, action, key)
	c.membershipAuthorize(t, "")
	a := l.state.Pending
	receipt := c.membershipActivate(t, "")
	head := l.state.Floor
	epoch := parent.Epoch
	if action == "remove" || action == "rotate" {
		epoch++
	}
	last := l.state.Changes[len(l.state.Changes)-1]
	if receipt == "" || len(l.state.Changes) != len(before.Changes)+1 || len(l.transfers) != transfers+2 ||
		a.Sequence != parent.Sequence+1 || head.Sequence != a.Sequence+1 || a.Tip != parent.Tip || head.Tip != parent.Tip ||
		head.Revision != parent.Revision+1 || head.Epoch != epoch || head.Record != head.Policy || head.Policy == parent.Policy ||
		last.Authorization.Head != a || last.Denial.Head != head || last.Confirmation.Head != head ||
		last.DeniedAt == 0 || last.ConfirmedAt < last.DeniedAt || last.Release.Instruction != (adminjournal.Instruction{}) ||
		!slices.Equal(before.Active.Epochs, l.state.Active.Epochs[:parent.Epoch]) {
		t.Fatal("administrative change did not preserve the exact data base")
	}
	spent := slices.Clone(before.Spent)
	proofs := last.Approval.Proofs
	if action == "admit" || key != nil {
		fp := ""
		role := access.MemberKey
		fresh := l.applicant.Grant.Recipient
		if key != nil {
			fp = hash(key.Public().(ed25519.PublicKey))
			role, fresh = access.WriterKey, fp
		}
		if len(proofs) != 1 || proofs[0].Recipient != l.applicant.Grant.Recipient || proofs[0].Writer != fp ||
			proofs[0].Receipt == "" || proofs[0].Expires <= last.ExposedAt || slices.Contains(spent, proofs[0].Nonce) ||
			!slices.Equal(last.Approval.Fresh, []access.Retirement{{Role: role, Epoch: epoch, Fingerprint: fresh}}) {
			t.Fatal("missing or unrelated possession proof")
		}
		spent = append(spent, proofs[0].Nonce)
	} else if len(proofs) != 0 {
		t.Fatal("a continuing recipient consumed an unrelated proof")
	}
	if !slices.Equal(l.state.Spent, spent) || l.state.Active.Recovery != before.Active.Recovery {
		t.Fatal("spent proofs or custody changed unexpectedly")
	}
	t.Logf("Confirmed A%d/P%d for %s in epoch %d", head.Revision, head.Revision, action, head.Epoch)
	return receipt
}

func membershipSigningKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	t.Cleanup(func() { clear(key) })
	return key
}

func TestMembershipWriterRoles(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	f := fixtureFor(t, "sha1", "sha256")
	// Preserve the locked source inode under the same kind of private
	// parent required by the incremental writer's physical checkout pin.
	writerRoot := filepath.Join(private(t), "writer")
	must(t, os.Rename(f.origin, writerRoot))
	f.origin = writerRoot
	dest, err := checkout.DestinationID(writerRoot)
	must(t, err)
	root, err := os.Stat(writerRoot)
	must(t, err)
	// Seven consecutive native changes share a policy lifetime. Each proof,
	// authorization and release still has its own short, live deadline.
	f.expires = time.Now().Add(45 * time.Minute).Unix()
	l := membershipStart(t, f, f.publish(t))
	l.membershipRoleStep(t, "admit", nil)
	old := l.applicant
	l.membershipRoleStep(t, "remove", nil)
	l.membershipRoleStep(t, "rotate", nil)
	id, recipient, err := f.publisher.age.Generate(t.Context())
	must(t, err)
	t.Cleanup(func() { clear(id) })
	l.applicant = Material{Identity: id, Grant: evidence.Grant{Recipient: hash([]byte(recipient)), Access: "reader"}, Retired: slices.Clone(l.state.Retired)}
	if l.applicant.Grant == old.Grant || l.state.Floor.Epoch != 3 {
		t.Fatal("reused a removed identity or skipped rotation")
	}
	for _, e := range l.line {
		if e.Kind == outergit.Policy {
			count, err := ageprovider.StanzaCount(e.Payloads["keys.age"])
			must(t, err)
			membershipCannotOpen(t, f.publisher, ageprovider.Keyring, count, id, e.Payloads["keys.age"])
		}
	}
	receipt := l.membershipRoleStep(t, "admit", nil)
	reader := l.membershipCheckHistory(t, receipt, f.origin)
	membershipCannotOpen(t, reader.reader, ageprovider.Keyring, 4, old.Identity, l.line[len(l.line)-1].Payloads["keys.age"])

	// Only a private descendant is created. The accepted outer line stays
	// at D1 plus administrative pairs throughout all permission probes.
	tip := incrementSource(t, f, "Private candidate for the writer role audit")
	child, err := f.publisher.data.Export(t.Context(), f.origin, f.export.Range().Tip, tip)
	must(t, err)
	first, second := membershipSigningKey(t), membershipSigningKey(t)
	host := incrementHost{root: root, pin: datajournal.Pin{Binding: f.cfg.Binding, Checkout: dest, Branch: l.j.Branch}, readAllowed: true, administration: l.j}
	l.membershipDataChecks(t, host, reader, child, nil, first, l.f.writer)
	for _, step := range []struct {
		action  string
		allowed ed25519.PrivateKey
		denied  []ed25519.PrivateKey
	}{
		{"promote", first, []ed25519.PrivateKey{second}},
		{"replace", second, []ed25519.PrivateKey{first}},
		{"demote", nil, []ed25519.PrivateKey{first, second}},
	} {
		receipt = l.membershipRoleStep(t, step.action, step.allowed)
		client := membershipInvite(t, f.cfg, l.applicant, l.state.Floor, receipt, f.expires-60)
		l.membershipDataChecks(t, host, client, child, step.allowed, step.denied...)
	}
	l.membershipCollisions(t, old, first, second)
}

// Read the activated checkpoint with the member's real grant. Give the
// publisher even a stale claim of writer status: the signed directory must
// reject it before the equal-tip shortcut or any signing callback.
func (l *membershipLab) membershipDataChecks(t *testing.T, host incrementHost, client membershipClient, child *bundle.Verified, allowed ed25519.PrivateKey, denied ...ed25519.PrivateKey) {
	t.Helper()
	ctx, head := t.Context(), l.state.Floor
	before, err := client.log.Read(ctx)
	must(t, err)
	var trail *auditTrail
	s, result, err := client.reader.receive(ctx, client.log, before.Generation, client.key, nil, &trail)
	must(t, err)
	want := ""
	if allowed != nil {
		want = hash(allowed.Public().(ed25519.PublicKey))
	}
	if !exactObservation(s, result) || result.Checkpoint != head || result.Digest != l.state.Audit ||
		trail == nil || trail.activeWriter != want || len(trail.entries) != len(l.line) || result.Data.Range() != l.f.export.Range() {
		t.Fatal("the current member observed a different writer grant or history")
	}
	cfg := l.f.cfg
	clock := func(ctx context.Context) (int64, error) {
		at, err := l.j.Now(ctx)
		if err != nil || at < max(s.TimeFloor, l.state.TimeFloor) {
			return 0, ErrTrust
		}
		return at, nil
	}
	pub, err := datapublish.Open(ctx, datapublish.Config{Binding: cfg.Binding, Root: cfg.Root, PointHelper: cfg.PointHelper,
		PointPin: cfg.PointPin, AgeDir: cfg.AgeDir, Bundle: client.reader.data, Limits: limits(), Now: clock})
	must(t, err)
	probe := func(key ed25519.PrivateKey, eligible bool, src *bundle.Verified) {
		t.Helper()
		material := client.key
		material.Grant.Access = "writer"
		host.f = &fixture{cfg: cfg, writer: key, author: material, origin: l.f.origin, publisher: client.reader, expires: l.f.expires}
		w := &incrementalWriter{reader: client.reader}
		req, _ := host.authorize(t, w, head, src.Range().Tip)
		if err := host.checkAdministration(ctx); (err == nil) != eligible || err != nil && !errors.Is(err, ErrTrust) {
			t.Fatal("administrative writer authorization disagrees with the active grant")
		}
		calls := 0
		in := datapublish.Input{Parent: head, Destination: client.reader.dst, Line: trail.entries, Grant: material.Grant,
			Identity: material.Identity, Writer: key.Public().(ed25519.PublicKey), Retired: material.Retired, Source: src,
			Attempt: req.Attempt, Scope: membershipDigest("prepare data", head, host.pin, req, src.Range().Digest), Expires: req.Authority.Expires,
			SignData: func(ctx context.Context, kind string, raw []byte) ([]byte, error) {
				calls++
				if !eligible || client.reader.CheckHead(ctx, head) != nil {
					return nil, ErrTrust
				}
				return w.sign(ctx, kind, raw)
			}}
		must(t, client.reader.CheckHead(ctx, head))
		draft, err := pub.Prepare(ctx, in)
		equal := src.Range().Tip.String() == head.Tip
		if !eligible || equal {
			expected := datapublish.ErrDenied
			if eligible {
				expected = datapublish.ErrNoChanges
			}
			if !errors.Is(err, expected) || calls != 0 || draft != nil {
				t.Fatal("ineligible or equal-tip preparation bypassed the writer check")
			}
			return
		}
		must(t, err)
		i := draft.Metadata()
		if calls != 1 || i.Writer != want || i.Member != client.key.Grant.Recipient || i.Parent != head || i.Result.Policy != head.Policy ||
			i.Result.Sequence != head.Sequence+1 || i.Result.Tip != req.Tip || i.Range != src.Range() || i.EpochFingerprint != trail.epochKey {
			t.Fatal("current writer did not prepare exactly one authorized data child")
		}
		// No delivery. Discard the private capability before the next pause.
	}
	for _, src := range []*bundle.Verified{l.f.export, child} {
		if allowed != nil {
			probe(allowed, true, src)
		}
		for _, key := range denied {
			probe(key, false, src)
		}
	}
	stored, err := l.j.Read(ctx)
	must(t, err)
	if !reflect.DeepEqual(stored, l.state) {
		t.Fatal("data preparation changed administration")
	}
	must(t, client.reader.CheckHead(ctx, head))
}
