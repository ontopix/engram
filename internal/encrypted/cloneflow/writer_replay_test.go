//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"crypto/ed25519"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/datapublish"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/journalstore"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/offlinepull"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/guard"
	"github.com/ontopix/engram/internal/hookexec"
	"github.com/ontopix/engram/internal/hooks"
	"github.com/ontopix/engram/internal/managedwrite"
	"github.com/ontopix/engram/internal/pullflow"
)

const (
	replayShared = "topics/why-files.md"
	replayOwn    = "topics/derived-state.md"
)

type replayWriter struct {
	incrementalWriter
	host      *incrementHost
	registry  *hooks.Registry
	order     cloneOrder
	invite    message
	transfers *transferCount
}

// Both writers start from the same locked synthetic genesis source. Make
// private, independent copies before either acceptance. Never repurpose an
// installed E4 checkout or copy a controller, grant, private key or journal.
func newReplayWriter(t *testing.T, f *fixture, p publication, admin adminjournal.Journal, keys additionalWriter, name string) *replayWriter {
	t.Helper()
	ctx := t.Context()
	cfg := f.cfg
	cfg.Scratch = private(t)
	r, err := Open(ctx, cfg)
	must(t, err)
	root := filepath.Join(private(t), name)
	must(t, os.Mkdir(root, 0700))
	dir, err := os.Open(root)
	must(t, err)
	t.Cleanup(func() { must(t, dir.Close()) })
	must(t, syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	info, err := dir.Stat()
	must(t, err)
	must(t, os.CopyFS(root, os.DirFS(f.origin)))
	git(t, root, "config", "--local", "user.name", name)
	git(t, root, "config", "--local", "user.email", name+"@example.invalid")
	repo, err := gitraw.Discover(ctx, root)
	must(t, err)
	_, err = guard.Install(ctx, repo)
	must(t, err)
	registry, err := hooks.NewRegistry(filepath.Join(private(t), "trust.json"))
	must(t, err)
	base := p.release.Result
	checkClean(t, root, base.Tip)
	compareCheckouts(t, f.origin, root)
	client := &fixture{cfg: cfg, writer: keys.signing, author: keys.material, publisher: r, origin: root, expires: f.expires}
	j, order, invite := inviteIncrement(t, client, r, base, p.receipt, root, "refs/heads/local", client.author)
	seed, err := j.Read(ctx)
	must(t, err)
	state, got, err := r.Receive(ctx, j, seed.Generation, client.author, nil)
	must(t, err)
	if !exactObservation(state, got) || got.Checkpoint != base || got.Digest != p.audit || got.Data == nil ||
		got.Data.OperationID() != p.creation.Operation || got.Data.Range() != f.export.Range() {
		t.Fatal("writer did not independently verify the initial encrypted history")
	}
	h := &incrementHost{f: client, root: info, pin: datajournal.Pin{Binding: base.Binding, Checkout: j.Pin.Checkout, Branch: j.Pin.Branch},
		readAllowed: true, administration: admin}
	store, anchor, err := journalstore.Data(private(t), &witness{})
	must(t, err)
	log := datajournal.Journal{Host: h, Pin: h.pin, Store: store, Anchor: anchor}
	_, err = log.Create(ctx)
	must(t, err)
	publisher, err := datapublish.Open(ctx, datapublish.Config{Binding: cfg.Binding, Root: cfg.Root, PointHelper: cfg.PointHelper,
		PointPin: cfg.PointPin, AgeDir: cfg.AgeDir, Bundle: r.data, Limits: limits(), Now: h.Now})
	must(t, err)
	w := incrementalWriter{reader: r, acquisition: j, decisions: newDecisionJournal(t, h, log, j), member: client.author,
		writer: client.writer.Public().(ed25519.PublicKey), publisher: publisher}
	tx, err := localbare.Open(ctx, r.bare, r.dst, r.identity)
	must(t, err)
	return &replayWriter{incrementalWriter: w, host: h, registry: registry, order: order, invite: invite, transfers: &transferCount{Transport: tx}}
}

func (w *replayWriter) file(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(w.order.destination, path))
	must(t, err)
	return b
}

func (w *replayWriter) stage(t *testing.T, path, marker string) []byte {
	t.Helper()
	updated := append(w.file(t, path), []byte("\n"+marker+"\n")...)
	must(t, os.WriteFile(filepath.Join(w.order.destination, path), updated, 0600))
	git(t, w.order.destination, "add", "--", path)
	return updated
}

func (w *replayWriter) accept(t *testing.T, path, marker string) gitraw.OID {
	t.Helper()
	w.stage(t, path, marker)
	engine := managedwrite.New(hookexec.New(w.registry))
	result, err := engine.Commit(t.Context(), managedwrite.Request{Store: w.order.destination, Message: marker})
	must(t, err)
	if !result.Created || result.Commit == nil || result.Ref != w.host.pin.Branch {
		t.Fatal("writer failed to accept its own change")
	}
	id, err := gitraw.ParseOID(gitraw.ObjectFormat(w.host.pin.Inner), *result.Commit)
	must(t, err)
	checkClean(t, w.order.destination, id.String())
	return id
}

// One explicit ordinary transfer to the disposable bare store. Prove a
// single direct child by receipt and independent authenticated read-back.
func (w *replayWriter) sendTo(t *testing.T, peer *replayWriter, parent evidence.Checkpoint, tip gitraw.OID) Result {
	t.Helper()
	ctx := t.Context()
	must(t, w.host.checkAdministration(ctx))
	req, export := w.host.authorize(t, &w.incrementalWriter, parent, tip)
	log := w.decisions.Data
	before, err := log.Read(ctx)
	must(t, err)
	if len(before.Attempts) != 0 || w.transfers.calls != 0 || req.Authority.MaxAttempts != 1 {
		t.Fatal("unexpected earlier attempt")
	}
	state, draft, err := w.prepare(ctx, before.Generation, req, export)
	must(t, err)
	if draft == nil || state.Last().Phase != datajournal.Prepared {
		t.Fatal("missing prepared ordinary increment")
	}
	sent, err := w.handoff(ctx, state, draft, w.transfers, hash([]byte(nonce())))
	must(t, err)
	if !sent.ExactReadback || sent.Expected != parent.Commit || w.transfers.calls != 1 {
		t.Fatal("unexpected transfer")
	}
	current, err := log.Read(ctx)
	must(t, err)
	done, err := w.reconcile(ctx, current.Generation, req.Attempt)
	must(t, err)
	a := done.Last()
	if len(done.Attempts) != 1 || a.Phase != datajournal.Confirmed || a.Mode != datajournal.Ordinary || a.Authority.Automatic ||
		a.Receipt.Parent != parent || a.Receipt.Occurrences != 1 || a.Receipt.Head != a.Child.Head || a.Child.Head.Sequence != parent.Sequence+1 ||
		a.Child.Head.Tip != tip.String() || a.Child.Writer != hash(w.writer) {
		t.Fatal("ordinary increment was not uniquely confirmed")
	}
	received, trail, err := peer.observe(ctx)
	must(t, err)
	receipt, err := trail.receipt(a.Intent, received)
	must(t, err)
	if receipt != a.Receipt || trail.activeWriter != hash(peer.writer) || received.Checkpoint != a.Child.Head ||
		received.Data.OperationID() != a.Child.Operation || received.Data.Range().Base.String() != parent.Tip || received.Data.Range().Tip != tip {
		t.Fatal("peer failed to authenticate the exact encrypted child")
	}
	return received
}

func TestWriterReplayRace(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	for _, scenario := range []string{"disjoint", "continue", "abort"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			f := fixtureFor(t, "sha1", "sha256")
			f.addIndependentWriter(t)
			p := f.publish(t)
			base := p.release.Result
			admin := incrementAdministration(t, f, p)
			a := newReplayWriter(t, f, p, admin, additionalWriter{signing: f.writer, material: f.author}, "alpha")
			b := newReplayWriter(t, f, p, admin, *f.additional, "beta")
			if a.host.pin.Checkout == b.host.pin.Checkout || a.member.Grant.Recipient == b.member.Grant.Recipient || a.writer.Equal(b.writer) {
				t.Fatal("writers share identity or checkout")
			}
			// Deterministic race: both accept from D1 before either sees a
			// competing change. B wins D2. A must integrate before any send.
			root := a.order.destination
			config := a.file(t, ".git/config")
			first := a.accept(t, replayOwn, "Alpha private note")
			original := first
			if scenario != "disjoint" {
				original = a.accept(t, replayShared, "Alpha shared edit")
			}
			own, shared := a.file(t, replayOwn), a.file(t, replayShared)
			incoming := b.accept(t, replayShared, "Beta shared edit")
			remote := b.file(t, replayShared)
			received := b.sendTo(t, a, base, incoming)
			checkClean(t, root, original.String())
			if _, err := os.Lstat(filepath.Join(root, ".git/objects", incoming.String()[:2], incoming.String()[2:])); !os.IsNotExist(err) {
				t.Fatal("observation installed the incoming commit")
			}
			session := a.replaySession(t, received, original)
			initial := session.review(t, offlinepull.Integrate)
			result := session.run(t, initial)
			if result.Replayed != 1 || result.Head == first || result.Head == incoming ||
				strings.TrimSpace(string(git(t, root, "rev-parse", "HEAD^"))) != incoming.String() ||
				!bytes.Equal(a.file(t, replayOwn), own) || !bytes.Equal(a.file(t, replayShared), remote) {
				t.Fatal("disjoint replay lost a change or used the wrong parent")
			}
			if scenario != "disjoint" {
				if result.State != "conflict" || result.Replay == [32]byte{} || !slices.Equal(result.Conflicts, []string{replayShared}) ||
					strings.TrimSpace(string(git(t, root, "rev-parse", a.host.pin.Branch))) != original.String() {
					t.Fatal("conflict did not retain both original commits")
				}
				checkClean(t, root, result.Head.String())
				session.assertBlocked(t, b, result)
				action, other := offlinepull.Continue, offlinepull.Abort
				if scenario == "abort" {
					action, other = other, action
				}
				stale := session.review(t, action)
				resolved := a.stage(t, replayShared, "Alpha shared edit")
				session.refuseOrder(t, action, stale)
				approved := session.review(t, action)
				session.refuseOrder(t, other, approved)
				wrong := approved
				wrong.replay[0] ^= 1
				session.refuseOrder(t, action, wrong)
				privateTip := result.Head
				result = session.run(t, approved)
				if action == offlinepull.Abort {
					if result.State != "aborted" || result.Head != original || !bytes.Equal(a.file(t, replayShared), shared) {
						t.Fatal("abort failed to restore the complete original branch")
					}
				} else if result.Replayed != 2 || !bytes.Equal(a.file(t, replayShared), resolved) ||
					strings.TrimSpace(string(git(t, root, "rev-parse", "HEAD^"))) != privateTip.String() {
					t.Fatal("continuation lost the staged resolution or earlier replay")
				}
			}
			checkClean(t, root, result.Head.String())
			repo, err := gitraw.Discover(ctx, root)
			must(t, err)
			must(t, pullflow.RequireIdle(repo))
			if repo.HeadRef != a.host.pin.Branch || result.Replay != [32]byte{} || len(result.Conflicts) != 0 ||
				len(git(t, root, "for-each-ref", "refs/heads/engram-pull/")) != 0 || !bytes.Equal(a.file(t, replayOwn), own) ||
				!bytes.Equal(a.file(t, ".git/config"), config) || a.transfers.calls != 0 {
				t.Fatal("unexpected replay residue, local change or implicit publication")
			}
			must(t, b.reader.CheckHead(ctx, received.Checkpoint))
			if scenario != "abort" {
				if result.State != "replayed" {
					t.Fatal("replay did not finish")
				}
				// A fresh explicit request may send only the new suffix.
				final := a.sendTo(t, b, received.Checkpoint, result.Head)
				inspectOuter(t, b.reader, final.Checkpoint, []byte("Alpha private note"), []byte("Beta shared edit"), []byte(final.Data.OperationID()))
			}
			checkClean(t, b.order.destination, incoming.String())
			checkClean(t, f.origin, base.Tip)
		})
	}
}
