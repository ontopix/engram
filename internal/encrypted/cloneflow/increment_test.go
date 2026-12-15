//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/datapublish"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/install"
	"github.com/ontopix/engram/internal/encrypted/journalstore"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/offlinepull"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/pullflow"
)

// One disposable source and one exclusive writer. The writer holds the
// fixture's directory lock throughout. Decisions have a separate journal.
type incrementHost struct {
	f              *fixture
	root           os.FileInfo
	pin            datajournal.Pin
	request        datajournal.Request
	readAllowed    bool
	administration adminjournal.Journal
	automaticGrant string
	clock, peak    int64
}

func (h *incrementHost) Now(ctx context.Context) (int64, error) {
	if h.clock != 0 {
		return h.clock, ctx.Err()
	}
	return now(ctx)
}
func (h *incrementHost) CheckReplay(context.Context, datajournal.Pin, datajournal.Replay) error {
	return ErrTrust
}
func (h *incrementHost) CheckObservation(ctx context.Context, p datajournal.Pin, i datajournal.Intent) error {
	if !h.readAllowed || p != h.pin || i.Request != h.request || h.f.cfg.Binding != p.Binding {
		return ErrTrust
	}
	return ctx.Err()
}
func (h *incrementHost) CheckDecision(ctx context.Context, p datajournal.Pin, req datajournal.Request) error {
	f := h.f
	if p != h.pin || req != h.request || !h.readAllowed || p.Binding != f.cfg.Binding ||
		req.Mode != datajournal.Ordinary && req.Mode != datajournal.Guarded || time.Now().Unix() >= req.Authority.Expires ||
		req.Authority.Automatic != (h.automaticGrant != "") || req.Authority.Automatic && (req.Mode != datajournal.Ordinary || req.Authority.Grant != h.automaticGrant) ||
		req.Authority.Member != f.author.Grant.Recipient || req.Authority.Writer != hash(f.writer.Public().(ed25519.PublicKey)) {
		return ErrTrust
	}
	here, e := os.Stat(f.origin)
	if e != nil || !os.SameFile(here, h.root) {
		return ErrTrust
	}
	id, e := checkout.DestinationID(f.origin)
	if e != nil || id != p.Checkout {
		return ErrTrust
	}
	store, e := managedread.Open(ctx, f.origin)
	if e != nil || pullflow.RequireIdle(store.Repository()) != nil {
		return ErrTrust
	}
	status, e := store.Status(ctx)
	if e != nil || len(status.Staged)+len(status.Unstaged) != 0 || status.Accepted.Ref == nil || *status.Accepted.Ref != p.Branch ||
		status.Accepted.Commit == nil || *status.Accepted.Commit != req.Tip || status.Upstream != nil {
		return ErrChanged
	}
	if h.peak != 0 {
		h.clock = h.peak - 10
	}
	return h.checkAdministration(ctx)
}

func inviteIncrement(t *testing.T, f *fixture, r *Reader, cp evidence.Checkpoint, receipt, dest, branch string, m Material) (clonejournal.Journal, cloneOrder, message) {
	t.Helper()
	id, err := checkout.DestinationID(dest)
	must(t, err)
	order := cloneOrder{receipt: receipt, destination: dest, branch: branch, operation: nonce(), minimum: cp, grant: m.Grant, expires: f.expires - 60}
	packet := issue(t, r.profile, evidence.Plan{Purpose: evidence.Invitation, Operation: order.operation, Subject: cp,
		Grant: m.Grant, Scope: invitationScope(receipt, id, branch), Expires: order.expires}, "administrator", "member")
	pin := clonejournal.Pin{Binding: cp.Binding, Checkout: id, Branch: branch, Approval: hash(packet.raw), Minimum: cp, Grant: m.Grant}
	j := journal(t, pin)
	_, err = j.Create(t.Context(), order.authenticate(r, packet))
	must(t, err)
	return j, order, packet
}

func incrementSource(t *testing.T, f *fixture, label string) gitraw.OID {
	t.Helper()
	return incrementWithMessage(t, f, label, label)
}

func incrementWithMessage(t *testing.T, f *fixture, label, message string) gitraw.OID {
	t.Helper()
	path := "topics/why-files.md"
	fd, err := os.OpenFile(filepath.Join(f.origin, path), os.O_APPEND|os.O_WRONLY, 0)
	must(t, err)
	_, err = fd.WriteString("\n" + label + "\n")
	must(t, err)
	must(t, fd.Close())
	git(t, f.origin, "add", "--", path)
	git(t, f.origin, "commit", "-q", "--no-gpg-sign", "-m", message)
	tip, err := gitraw.ParseOID(gitraw.ObjectFormat(f.cfg.Binding.Inner), strings.TrimSpace(string(git(t, f.origin, "rev-parse", "HEAD"))))
	must(t, err)
	checkClean(t, f.origin, tip.String())
	return tip
}

// The local receiver accepts the exact child but its response is lost.
// The real update must see the external seal and immutable intent first.
type lostDataReply struct {
	outergit.Transport
	log      datajournal.Journal
	calls    int
	accepted bool
}

func (s *lostDataReply) CompareAndSwap(ctx context.Context, u outergit.Update, pack io.Reader) (outergit.LocalResult, error) {
	s.calls++
	current, e := s.log.Read(ctx)
	a := current.Last()
	if e != nil || a.Phase != datajournal.Unknown || a.Dispatch.At == 0 || a.Dispatch.Handle == "" ||
		u.Expected != a.View.Head.Commit || u.Tip != a.Child.Head.Commit || u.Kind != outergit.Data || u.Intermediate != "" {
		return outergit.LocalResult{}, ErrTrust
	}
	result, e := s.Transport.CompareAndSwap(ctx, u, pack)
	if e != nil {
		return result, e
	}
	s.accepted = true
	return result, ErrChanged
}

func (h *incrementHost) authorize(t *testing.T, w *incrementalWriter, parent evidence.Checkpoint, tip gitraw.OID) (datajournal.Request, func(context.Context, evidence.Checkpoint) (*bundle.Verified, error)) {
	t.Helper()
	return h.authorizeDecision(t, w, parent, tip, datajournal.Decision{})
}

func (h *incrementHost) authorizeDecision(t *testing.T, w *incrementalWriter, parent evidence.Checkpoint, tip gitraw.OID, d datajournal.Decision) (datajournal.Request, func(context.Context, evidence.Checkpoint) (*bundle.Verified, error)) {
	t.Helper()
	f := h.f
	req := datajournal.Request{Mode: datajournal.Ordinary, Attempt: nonce(), Tip: tip.String(),
		Authority: datajournal.Authority{Grant: hash([]byte(nonce())), Limits: hash([]byte("one local synthetic D")), Member: f.author.Grant.Recipient,
			Writer: hash(f.writer.Public().(ed25519.PublicKey)), Expires: f.expires - 65, Freshness: datajournal.Continuity, MaxAttempts: 1}}
	if d.ID != "" {
		if d.Base != parent {
			t.Fatal("decision differs from the authorized base")
		}
		req.Mode, req.Decision = datajournal.Guarded, d
	} else if h.automaticGrant != "" {
		req.Authority.Automatic, req.Authority.Grant = true, h.automaticGrant
	}
	h.request = req
	signed := false
	w.sign = func(ctx context.Context, kind string, raw []byte) ([]byte, error) {
		record, err := wire.ParseRecord(raw)
		if err != nil || signed || kind != wire.Data || record.Kind != kind || record.Binding != f.publisher.wirePin() ||
			record.Parent != parent.Commit || record.Previous != parent.Record || record.Policy != parent.Policy ||
			record.Revision != parent.Revision || record.Epoch != parent.Epoch || record.Sequence != parent.Sequence+1 ||
			req.Tip == parent.Tip || h.CheckDecision(ctx, h.pin, req) != nil {
			return nil, ErrTrust
		}
		want, err := record.MarshalText()
		if err != nil || !bytes.Equal(raw, want) {
			return nil, ErrTrust
		}
		signed = true
		return ed25519.Sign(f.writer, want), nil
	}
	export := func(ctx context.Context, base evidence.Checkpoint) (*bundle.Verified, error) {
		if base != parent || h.request != req {
			return nil, ErrChanged
		}
		var from gitraw.OID
		if tip.String() != base.Tip {
			var e error
			from, e = gitraw.ParseOID(tip.Format(), base.Tip)
			if e != nil {
				return nil, ErrTrust
			}
		}
		return w.reader.data.Export(ctx, f.origin, from, tip)
	}
	return req, export
}

func TestEncryptedIncrementLostAcknowledgment(t *testing.T) {
	exerciseIncrement(t, "sha1", "sha256", "lost")
}

func TestEncryptedIncrementRevokedBeforeTransfer(t *testing.T) {
	exerciseIncrement(t, "sha256", "sha1", "freeze")
}

func TestEncryptedIncrementClockRegression(t *testing.T) {
	exerciseIncrement(t, "sha1", "sha1", "clock")
}

func TestEncryptedIncrementDeliveryClockRegression(t *testing.T) {
	exerciseIncrement(t, "sha1", "sha256", "delivery-clock")
}

func TestEncryptedIncrementDeliveryExpiry(t *testing.T) {
	exerciseIncrement(t, "sha256", "sha1", "delivery-expiry")
}

type stageClock struct {
	outergit.Transport
	host *incrementHost
}

func (s stageClock) Advertise(ctx context.Context, b outergit.Binding) (outergit.Advertisement, error) {
	if s.host.peak == 0 {
		s.host.peak = time.Now().Unix() + 60
		s.host.clock = s.host.peak
	}
	return s.Transport.Advertise(ctx, b)
}

func exerciseIncrement(t *testing.T, inner, outer, fault string) {
	t.Helper()
	t.Setenv("PATH", "/usr/bin:/bin")
	ctx := t.Context()
	f := fixtureFor(t, inner, outer)
	if fault == "later" || fault == "guarded-replay" {
		f.addIndependentWriter(t)
	}
	// Keep the original open directory lock and give this existing writer
	// its own stable private parent, distinct from the reader's destination.
	writerRoot := filepath.Join(private(t), "writer")
	must(t, os.Rename(f.origin, writerRoot))
	f.origin = writerRoot
	published := f.publish(t)
	initial, receipt := published.release.Result, published.receipt
	r := f.publisher
	acquisition, _, _ := inviteIncrement(t, f, r, initial, receipt, writerRoot, "refs/heads/local", f.author)
	seed, err := acquisition.Read(ctx)
	must(t, err)
	_, _, err = r.Receive(ctx, acquisition, seed.Generation, f.author, nil)
	must(t, err)
	root, e := os.Stat(writerRoot)
	must(t, e)
	host := &incrementHost{f: f, root: root, pin: datajournal.Pin{Binding: initial.Binding, Checkout: acquisition.Pin.Checkout, Branch: acquisition.Pin.Branch}, readAllowed: true, administration: incrementAdministration(t, f, published)}
	disk, slot := private(t), &witness{}
	openLog := func() datajournal.Journal {
		store, anchor, err := journalstore.Data(disk, slot)
		must(t, err)
		return datajournal.Journal{Host: host, Pin: host.pin, Store: store, Anchor: anchor}
	}
	log := openLog()
	state, err := log.Create(ctx)
	must(t, err)
	writerKey := f.writer.Public().(ed25519.PublicKey)
	// Only the preparer's last private sample jumps ahead. The very
	// next call to the host clock sees a lower value above both journals.
	privateTime := host.Now
	if fault == "delivery-clock" || fault == "delivery-expiry" {
		privateTime = func(ctx context.Context) (int64, error) {
			curr, e := log.Read(ctx)
			if e != nil {
				return 0, e
			}
			if curr.Last().Phase == datajournal.Unknown && host.peak == 0 {
				host.peak = time.Now().Unix() + 60
				if fault == "delivery-expiry" {
					host.peak = curr.Last().Authority.Expires
				}
				host.clock = host.peak - 10
				return host.peak, nil
			}
			return host.Now(ctx)
		}
	}
	publisher, err := datapublish.Open(ctx, datapublish.Config{Binding: f.cfg.Binding, Root: f.cfg.Root, PointHelper: f.cfg.PointHelper,
		PointPin: f.cfg.PointPin, AgeDir: f.cfg.AgeDir, Bundle: r.data, Limits: limits(), Now: privateTime})
	must(t, err)
	w := incrementalWriter{reader: r, acquisition: acquisition, decisions: newDecisionJournal(t, host, log, acquisition), member: f.author, writer: writerKey, publisher: publisher}
	tx, err := localbare.Open(ctx, r.bare, r.dst, r.identity)
	must(t, err)
	lost := &lostDataReply{Transport: tx, log: log}
	if fault == "guarded-replay" {
		guardAlreadySatisfiedReplay(t, &w, host, published)
		return
	}
	if fault == "automatic-clock" {
		automaticClock(t, &w, host, lost, published)
		return
	}
	if strings.HasPrefix(fault, "guarded") {
		exerciseGuarded(t, &w, host, lost, published, fault)
		return
	}
	const marker = "Private E6 change after genesis"
	tip := incrementSource(t, f, marker)
	req, export := host.authorize(t, &w, initial, tip)
	if fault == "freeze" {
		checkPendingDataPreflight(t, w, published, state, req)
	}
	state, draft, err := w.prepare(ctx, state.Generation, req, export)
	must(t, err)
	if draft == nil || state.Last().Phase != datajournal.Prepared {
		t.Fatal("missing prepared data intent")
	}
	proposal := draft.proposal
	if fault == "clock" || fault == "delivery-clock" || fault == "delivery-expiry" {
		var wrapped outergit.Transport = stageClock{Transport: lost, host: host}
		var expected error = outergit.ErrBlocked
		if fault == "delivery-clock" {
			wrapped = lost
			expected = datajournal.ErrTime
		} else if fault == "delivery-expiry" {
			wrapped = lost
			expected = datapublish.ErrTime
		}
		report, e := w.handoff(ctx, state, draft, wrapped, hash([]byte(nonce())))
		if !errors.Is(e, expected) || report.Dispatch != outergit.BeforeHandoff || lost.calls != 0 || host.peak == 0 || host.clock >= host.peak {
			t.Fatalf("clock regression permitted dispatch: %v", e)
		}
		retained, e := openLog().Read(ctx)
		must(t, e)
		if retained.Last().Phase != datajournal.Unknown || retained.TimeFloor != host.peak || retained.Last().Dispatch.At == 0 {
			t.Fatal("staging clock or exposure lost")
		}
		if fault == "delivery-expiry" && (retained.TimeFloor != req.Authority.Expires || host.clock != req.Authority.Expires-10) {
			t.Fatal("failed to retain the exclusive delivery deadline across rollback")
		}
		if _, e := openLog().ProtectTime(ctx, retained.Generation, req.Attempt, retained.TimeFloor); !errors.Is(e, datajournal.ErrTime) {
			t.Fatal("reopened host accepted the regressed clock")
		}
		must(t, r.CheckHead(ctx, initial))
		return
	}
	if fault == "freeze" {
		denied := w
		denied.acquisition.Anchor = nil
		if _, e := denied.handoff(ctx, state, draft, lost, hash([]byte(nonce()))); !errors.Is(e, ErrTrust) || lost.calls != 0 {
			t.Fatal("missing acquisition evidence reached handoff")
		}
		still, e := log.Read(ctx)
		must(t, e)
		if still.Last().Phase != datajournal.Prepared || still.Generation != state.Generation {
			t.Fatal("missing acquisition evidence exposed data")
		}
		wrapped := &withdrawDuringStaging{Transport: lost, host: host}
		sent, e := w.handoff(ctx, state, draft, wrapped, hash([]byte(nonce())))
		if !errors.Is(e, outergit.ErrBlocked) || sent.Dispatch != outergit.BeforeHandoff || lost.calls != 0 || !wrapped.frozen {
			t.Fatal("withdrawal missed the final gate")
		}
		must(t, r.CheckHead(ctx, initial))
		w.decisions.Data = openLog()
		recovered, e := w.decisions.Data.Read(ctx)
		must(t, e)
		if recovered.Last().Phase != datajournal.Unknown || recovered.Last().Dispatch.At == 0 {
			t.Fatal("lost prior exposure marker")
		}
		if _, e := w.reconcile(ctx, recovered.Generation, req.Attempt); !errors.Is(e, datajournal.ErrUnknown) {
			t.Fatal("unchanged parent established non-delivery")
		}
		checkUnsettledFreeze(t, host, w.decisions.Data)
		latest, e := w.decisions.Data.Read(ctx)
		must(t, e)
		if _, e = w.decisions.Protected().Prepare(ctx, latest.Generation, req, func(context.Context, datajournal.Pin, datajournal.Request) (datajournal.Proposal, error) {
			t.Fatal("withdrawn operation retried")
			return datajournal.Proposal{}, ErrTrust
		}); !errors.Is(e, datajournal.ErrBlocked) {
			t.Fatal("pending exposure was cleared")
		}
		checkClean(t, f.origin, tip.String())
		return
	}
	sent, err := w.handoff(ctx, state, draft, lost, hash([]byte(nonce())))
	if !errors.Is(err, outergit.ErrUncertain) || sent.Dispatch != outergit.TransferPossible || sent.ExactReadback || !lost.accepted || lost.calls != 1 {
		t.Fatalf("expected one accepted data update with a lost reply, got %v (calls %d)", err, lost.calls)
	}
	if _, err := w.handoff(ctx, state, draft, lost, hash([]byte(nonce()))); !errors.Is(err, datapublish.ErrSpent) || lost.calls != 1 {
		t.Fatal("repeated data handoff")
	}
	// Reopen from the private disk state. The original sender, temporary
	// candidate and response are all gone. A new attempt cannot even observe.
	draft = nil
	w.sign = nil
	w.decisions.Data = openLog()
	current, err := w.decisions.Data.Read(ctx)
	must(t, err)
	pending := current.Last()
	if pending.Phase != datajournal.Unknown || pending.Proposal != proposal || pending.Dispatch.At == 0 {
		t.Fatal("unknown attempt was not retained")
	}
	before, err := acquisition.Read(ctx)
	must(t, err)
	_, err = w.decisions.Protected().Prepare(ctx, current.Generation, req, func(context.Context, datajournal.Pin, datajournal.Request) (datajournal.Proposal, error) {
		t.Fatal("unresolved request caused a second observation")
		return datajournal.Proposal{}, ErrTrust
	})
	if !errors.Is(err, datajournal.ErrBlocked) {
		t.Fatal("uncertain dispatch allowed a new attempt")
	}
	host.readAllowed = false
	current, err = w.decisions.Data.Read(ctx)
	must(t, err)
	if _, err = w.reconcile(ctx, current.Generation, req.Attempt); !errors.Is(err, datajournal.ErrBlocked) {
		t.Fatal("observed without reconciliation permission")
	}
	after, err := acquisition.Read(ctx)
	must(t, err)
	if before.Generation != after.Generation {
		t.Fatal("denied reconciliation advanced acquisition")
	}
	host.readAllowed = true
	current, err = w.decisions.Data.Read(ctx)
	must(t, err)
	reconciler := incrementalWriter{reader: r, acquisition: acquisition, decisions: w.decisions, member: f.author}
	if fault == "later" {
		later := publishFromSecondWriter(t, f, published, proposal.Child.Head, host.administration)
		still, e := reconciler.decisions.Data.Read(ctx)
		must(t, e)
		if still.Last().Phase != datajournal.Unknown || still.Generation != current.Generation {
			t.Fatal("another writer resolved local uncertainty")
		}
		resolved, e := reconciler.reconcile(ctx, still.Generation, req.Attempt)
		must(t, e)
		a := resolved.Last()
		if a.Phase != datajournal.Confirmed || a.Receipt.Child != proposal.Child || a.Receipt.Occurrences != 1 ||
			a.Receipt.Head != later || a.Receipt.Head.Sequence != a.Receipt.Child.Head.Sequence+1 || lost.calls != 1 ||
			a.Dispatch != pending.Dispatch {
			t.Fatal("failed to reconcile unknown D2 through independent D3")
		}
		checkClean(t, f.origin, tip.String())
		return
	}
	final, err := reconciler.reconcile(ctx, current.Generation, req.Attempt)
	must(t, err)
	last := final.Last()
	if last.Phase != datajournal.Confirmed || last.Receipt.Head != proposal.Child.Head || last.Receipt.Child != proposal.Child ||
		last.Receipt.Occurrences != 1 || last.Dispatch != pending.Dispatch || lost.calls != 1 {
		t.Fatal("missing exact inclusion or repeated dispatch")
	}
	if _, err := reconciler.reconcile(ctx, final.Generation, req.Attempt); !errors.Is(err, datajournal.ErrChanged) {
		t.Fatal("reconfirmed a terminal attempt")
	}
	// A new local request at equality still re-audits the policy. There
	// must be no second operation, signature or conditional update.
	current, err = w.decisions.Data.Read(ctx)
	must(t, err)
	equalReq, equalExport := host.authorize(t, &w, last.Receipt.Head, tip)
	equal, d, err := w.prepare(ctx, current.Generation, equalReq, equalExport)
	must(t, err)
	if d != nil || len(equal.Attempts) != 1 || equal.Last().Phase != datajournal.Confirmed || lost.calls != 1 {
		t.Fatal("equal tip republished")
	}
	// A reader starting at the original independent invitation accepts both
	// the old history and the new range without the writer's signing key.
	cfg := f.cfg
	cfg.Scratch = private(t)
	secondary, err := Open(ctx, cfg)
	must(t, err)
	dest := filepath.Join(private(t), "clone")
	j, order, invite := inviteIncrement(t, f, secondary, initial, receipt, dest, "refs/heads/reader", f.member)
	s, err := j.Read(ctx)
	must(t, err)
	s, read, err := secondary.Receive(ctx, j, s.Generation, f.member, nil)
	must(t, err)
	if read.Checkpoint != last.Receipt.Head || read.Data == nil || read.Data.OperationID() != proposal.Child.Operation ||
		read.Data.Range().Base.String() != initial.Tip || read.Data.Range().Tip != tip {
		t.Fatal("reader missed D2")
	}
	approval := install.Approval{Pin: j.Pin, Observed: s.Observed, Destination: dest, Attempt: nonce(),
		Operation: read.Data.OperationID(), Range: read.Data.Range(), Expires: order.expires}
	installed, err := install.Install(ctx, j, s.Generation, read.Data, approval, func(ctx context.Context) (install.Approval, error) {
		if e := secondary.Recheck(ctx, read, f.member, time.Now().Unix()); e != nil {
			return install.Approval{}, e
		}
		if _, e := order.match(secondary, j.Pin, invite); e != nil {
			return install.Approval{}, e
		}
		return install.Approval{Pin: j.Pin, Observed: s.Observed, Destination: order.destination, Attempt: approval.Attempt,
			Operation: read.Data.OperationID(), Range: read.Data.Range(), Expires: order.expires}, nil
	})
	must(t, err)
	if installed.Installation.CompletedAt == 0 || installed.Installation.Head != read.Checkpoint {
		t.Fatal("missing incremental installation receipt")
	}
	checkClean(t, dest, tip.String())
	compareCheckouts(t, f.origin, dest)
	config, err := os.ReadFile(filepath.Join(dest, ".git/config"))
	must(t, err)
	// Publish D3 normally, then locate D2 under the new tip by exact
	// predecessor, record and operation. D3 cannot stand in for D2.
	const laterMarker = "Another private change after reconciliation"
	later := incrementSource(t, f, laterMarker)
	req3, export3 := host.authorize(t, &w, last.Receipt.Head, later)
	state, draft, err = w.prepare(ctx, equal.Generation, req3, export3)
	must(t, err)
	counter := &transferCount{Transport: tx}
	sent, err = w.handoff(ctx, state, draft, counter, hash([]byte(nonce())))
	must(t, err)
	if !sent.ExactReadback || counter.calls != 1 || sent.Expected != proposal.Child.Head.Commit {
		t.Fatal("unexpected D3 update")
	}
	current, err = w.decisions.Data.Read(ctx)
	must(t, err)
	resolved, err := reconciler.reconcile(ctx, current.Generation, req3.Attempt)
	must(t, err)
	d3 := resolved.Last()
	if d3.Phase != datajournal.Confirmed || d3.Receipt.Child.Operation == last.Child.Operation || d3.Receipt.Occurrences != 1 {
		t.Fatal("wrong D3 receipt")
	}
	inspectOuter(t, r, d3.Receipt.Head, []byte(marker), []byte(laterMarker), []byte(initial.Tip), []byte(tip.String()), []byte(proposal.Child.Operation), []byte(receipt))
	clear(f.writer)
	clear(f.admin)
	clear(f.author.Identity)
	clear(f.custodian)
	s, read, trail := refreshInstalledReader(t, cfg, secondary, j, f.member, dest, read, d3.Receipt.Head, laterMarker)
	included, err := trail.receipt(last.Intent, read)
	must(t, err)
	if included.Child != proposal.Child || included.Head != d3.Receipt.Head || included.Occurrences != 1 {
		t.Fatal("could not locate D2 beneath D3")
	}
	if read.Checkpoint != d3.Receipt.Head || read.Data == nil || read.Data.OperationID() != d3.Child.Operation ||
		read.Data.Range().Base != tip || read.Data.Range().Tip != later {
		t.Fatal("authenticated reader missed the increment")
	}
	if s.Installation != installed.Installation || s.Observed.Head == s.Installation.Head {
		t.Fatal("observation claimed integration")
	}
	target := offlinepull.Target{Root: dest, Branch: j.Pin.Branch, Original: tip,
		Checkpoint: d3.Receipt.Head, OperationID: d3.Child.Operation, Span: read.Data.Range()}
	blocked := true
	checkTime := func(ctx context.Context, d offlinepull.Decision) error {
		if d.Target != target || d.Action != offlinepull.Integrate || s.Installation.Head != last.Receipt.Head || !exactObservation(s, read) {
			return ErrTrust
		}
		checked, e := j.RecheckIntegration(ctx, s.Generation, s.Observed, order.expires)
		if e != nil {
			return e
		}
		s = checked
		return ctx.Err()
	}
	bridge := offlinepull.Bridge{Local: pullflow.EncryptedLab{}, Final: checkTime,
		Authorize: func(ctx context.Context, d offlinepull.Decision) error {
			if _, e := order.match(secondary, j.Pin, invite); e != nil {
				return e
			}
			return checkTime(ctx, d)
		},
		Guard: func(ctx context.Context, d offlinepull.Decision) error {
			if blocked || len(d.Transform) > 0 || d.Target != target {
				return ErrTrust
			}
			return ctx.Err()
		}}
	if _, e := bridge.Run(ctx, offlinepull.Integrate, target, read.Data, [32]byte{}); !errors.Is(e, offlinepull.ErrGuard) {
		t.Fatalf("missing local hold refusal: %v", e)
	}
	checkClean(t, dest, tip.String())
	blocked = false
	applied, err := bridge.Run(ctx, offlinepull.Integrate, target, read.Data, [32]byte{})
	must(t, err)
	if applied.State != "fast-forwarded" || applied.Incoming != later || applied.Head != later || applied.Outer.String() != read.Checkpoint.Commit {
		t.Fatal("wrong encrypted fast-forward")
	}
	currentConfig, err := os.ReadFile(filepath.Join(dest, ".git/config"))
	must(t, err)
	if !bytes.Equal(config, currentConfig) {
		t.Fatal("reader configuration changed")
	}
	checkClean(t, dest, later.String())
	compareCheckouts(t, f.origin, dest)
}
