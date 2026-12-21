//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/bindinggate"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/datapublish"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/install"
	"github.com/ontopix/engram/internal/encrypted/journalstore"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/managedread"
)

func (f *fixture) addIndependentWriter(t *testing.T) {
	t.Helper()
	id, recipient, err := f.publisher.age.Generate(t.Context())
	must(t, err)
	_, key, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	t.Cleanup(func() { clear(id); clear(key) })
	f.additional = &additionalWriter{signing: key, material: Material{Identity: id,
		Grant: evidence.Grant{Recipient: hash([]byte(recipient)), Access: "writer"}, Retired: []access.Retirement{}}}
}

func TestEncryptedIncrementUnknownBelowIndependentSuccessor(t *testing.T) {
	exerciseIncrement(t, "sha256", "sha1", "later")
}

// A is still uncertain about D2. B knows only the initially authenticated
// invitation, B's approved keys and the shared encrypted destination. It
// reconstructs D2 from scratch, writes D3 and confirms under B's own slot.
// No state from A's publication journal is consumed or copied into B.
func publishFromSecondWriter(t *testing.T, a *fixture, initial publication, expected evidence.Checkpoint, admin adminjournal.Journal) evidence.Checkpoint {
	t.Helper()
	if a.additional == nil || a.additional.signing.Equal(a.writer) || a.additional.material.Grant.Recipient == a.author.Grant.Recipient {
		t.Fatal("writer identities overlap")
	}
	return publishFromInstallation(t, a.cfg, *a.additional, initial.release.Result, initial.receipt, expected, admin, a.expires, true).Receipt.Head
}

// The writer receives just its own signing and decryption identities and
// an independently authorized checkpoint. Its inner clone starts absent.
func publishRestored(t *testing.T, cfg Config, keys additionalWriter, minimum evidence.Checkpoint, receipt string, expected evidence.Checkpoint, admin adminjournal.Journal, expires int64) evidence.Checkpoint {
	t.Helper()
	return publishFromInstallation(t, cfg, keys, minimum, receipt, expected, admin, expires, false).Receipt.Head
}

func publishFromInstallation(t *testing.T, cfg Config, keys additionalWriter, minimum evidence.Checkpoint, receipt string, expected evidence.Checkpoint, admin adminjournal.Journal, expires int64, automatic bool) datajournal.Attempt {
	t.Helper()
	ctx := t.Context()
	cfg.Scratch = private(t)
	reader, err := Open(ctx, cfg)
	must(t, err)
	dest := filepath.Join(private(t), "restored-writer")
	b := &fixture{cfg: cfg, writer: keys.signing, author: keys.material, publisher: reader, origin: dest, expires: expires}
	j, order, invite := inviteIncrement(t, b, reader, minimum, receipt, dest, "refs/heads/local", b.author)
	start, err := j.Read(ctx)
	must(t, err)
	s, got, err := reader.Receive(ctx, j, start.Generation, b.author, nil)
	must(t, err)
	if got.Data == nil || got.Checkpoint != expected {
		t.Fatal("restored writer missed its approved parent")
	}
	approval := install.Approval{Pin: j.Pin, Observed: s.Observed, Destination: dest,
		Attempt: nonce(), Operation: got.Data.OperationID(), Range: got.Data.Range(), Expires: order.expires}
	_, err = install.Install(ctx, j, s.Generation, got.Data, approval, func(ctx context.Context) (install.Approval, error) {
		if e := reader.Recheck(ctx, got, b.author, time.Now().Unix()); e != nil {
			return install.Approval{}, e
		}
		if _, e := order.match(reader, j.Pin, invite); e != nil {
			return install.Approval{}, e
		}
		return install.Approval{Pin: j.Pin, Observed: s.Observed, Destination: order.destination, Attempt: approval.Attempt,
			Operation: got.Data.OperationID(), Range: got.Data.Range(), Expires: order.expires}, nil
	})
	must(t, err)
	lock, err := os.Open(dest)
	must(t, err)
	defer lock.Close()
	must(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	physical, err := lock.Stat()
	must(t, err)
	host := &incrementHost{f: b, root: physical, pin: datajournal.Pin{Binding: cfg.Binding, Checkout: j.Pin.Checkout, Branch: j.Pin.Branch},
		readAllowed: true, administration: admin}
	store, slot, err := journalstore.Data(private(t), &witness{})
	must(t, err)
	log := datajournal.Journal{Host: host, Pin: host.pin, Store: store, Anchor: slot}
	state, err := log.Create(ctx)
	must(t, err)
	publisher, err := datapublish.Open(ctx, datapublish.Config{Binding: cfg.Binding, Root: cfg.Root, PointHelper: cfg.PointHelper,
		PointPin: cfg.PointPin, AgeDir: cfg.AgeDir, Bundle: reader.data, Limits: limits(), Now: host.Now})
	must(t, err)
	writer := incrementalWriter{reader: reader, acquisition: j, decisions: newDecisionJournal(t, host, log, j), member: b.author,
		writer: b.writer.Public().(ed25519.PublicKey), publisher: publisher}
	var installation *installedHost
	if automatic {
		// Opt in under an independent permission before accepting local work.
		permission := bindinggate.Request{ID: hash([]byte(nonce())), Mode: bindinggate.Automatic, Action: bindinggate.Synchronize,
			Tip: expected.Tip, Expires: expires - 65}
		var gate bindinggate.Gate
		installation, gate = bindInstalled(t, cfg, j, dest, permission)
		must(t, gate.Grant(ctx, permission))
		writer.permission, host.automaticGrant = &gate, permission.ID
	}
	tip := incrementSource(t, b, "Private update by an authorized restored writer")
	if automatic {
		// Follow only the audited direct child approved by this synthetic host.
		local, e := managedread.Open(ctx, dest)
		must(t, e)
		line, e := local.AuditAccepted(ctx)
		must(t, e)
		if line.Validation.HasErrors() || line.Tip != tip.String() || len(line.Audits) < 2 ||
			line.Audits[len(line.Audits)-2].Candidate != expected.Tip {
			t.Fatal("post-commit candidate lost branch continuity")
		}
		installation.accepted = line.Tip
	}
	req, export := host.authorize(t, &writer, got.Checkpoint, tip)
	if automatic {
		// A missing provider blocks synchronization after local acceptance.
		// Keep the commit and make no observation, even via another protocol.
		before, e := j.Read(ctx)
		must(t, e)
		denied, missing := writer, *writer.permission
		missing.Provider = nil
		denied.permission = &missing
		if _, draft, e := denied.prepare(ctx, state.Generation, req, export); !errors.Is(e, ErrTrust) || draft != nil {
			t.Fatal("automatic operation ignored provider loss")
		}
		after, e := j.Read(ctx)
		must(t, e)
		still, e := log.Read(ctx)
		must(t, e)
		if before.Generation != after.Generation || still.Generation != state.Generation || len(still.Attempts) != 0 {
			t.Fatal("post-commit refusal observed or prepared a transfer")
		}
		checkClean(t, dest, tip.String())
		// A later explicit host invocation has its own new attempt.
		req, export = host.authorize(t, &writer, got.Checkpoint, tip)
	}
	state, draft, err := writer.prepare(ctx, state.Generation, req, export)
	must(t, err)
	tx, err := localbare.Open(ctx, reader.bare, reader.dst, reader.identity)
	must(t, err)
	counted := &transferCount{Transport: tx}
	sent, err := writer.handoff(ctx, state, draft, counted, hash([]byte(nonce())))
	must(t, err)
	if !sent.ExactReadback || sent.Expected != got.Checkpoint.Commit || counted.calls != 1 {
		t.Fatal("restored writer did not publish one direct child")
	}
	after, err := log.Read(ctx)
	must(t, err)
	confirmed, err := writer.reconcile(ctx, after.Generation, req.Attempt)
	must(t, err)
	final := confirmed.Last()
	if final.Authority.Automatic != automatic || final.Phase != datajournal.Confirmed || final.Receipt.Head.Tip != tip.String() || final.Receipt.Child.Writer != req.Authority.Writer ||
		final.Receipt.Parent != got.Checkpoint {
		t.Fatal("restored writer failed to confirm the update")
	}
	return final
}
