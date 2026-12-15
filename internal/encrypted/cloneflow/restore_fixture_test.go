//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/bindinggate"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/datapublish"
	"github.com/ontopix/engram/internal/encrypted/journalstore"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/policychange"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

// The five roles belong to one binding, under the source fixture's exclusive
// operation lock. Only the acquisition journal uses E4's state/next layout.
const (
	restoreAcquisition = iota
	restoreAdmin
	restoreData
	restoreDecision
	restoreGrants
	restoreRoles
)

type restoreLab struct {
	*membershipLab
	w          incrementalWriter
	host       *incrementHost
	permission *restorePermission
	dirs       [restoreRoles]string
	slots      [restoreRoles]*witness
	tip        gitraw.OID
	manual     datajournal.Request
	ordinary   datajournal.Request
	automatic  bindinggate.Request
}

// The existing source fixture only issues and uses grants. Give its
// operator separate authority to retire exactly the two fixture grants.
type restorePermission struct {
	*sourcePermission
	retire [2]string
}

func (p *restorePermission) Authorize(ctx context.Context, c bindinggate.Check) error {
	if c.Step == bindinggate.Revocation {
		if c.Pin != p.pin || c.Request.ID == "" || !slices.Contains(p.retire[:], c.Request.ID) {
			return ErrTrust
		}
		return ctx.Err()
	}
	return p.sourcePermission.Authorize(ctx, c)
}

// The shared constructors own their scratch directories. Take an exact
// copy of just their bootstrap image into a named, restorable directory
// before any subsequent writes. Keep the original, independent anchor.
func restoreBootstrap(t *testing.T, dir string, images adminjournal.Images, slot clonejournal.Anchor) adminjournal.Images {
	t.Helper()
	ctx := t.Context()
	seal, err := slot.Load(ctx)
	must(t, err)
	if seal.Generation != 1 {
		t.Fatal("expected a fresh journal")
	}
	raw, err := images.Get(ctx, seal)
	must(t, err)
	dst, err := journalstore.Admin(dir)
	must(t, err)
	must(t, dst.Put(ctx, seal, raw))
	return dst
}

func newRestoreLab(t *testing.T) *restoreLab {
	t.Helper()
	ctx := t.Context()
	f := fixtureFor(t, "sha1", "sha256")
	root := filepath.Join(private(t), "writer")
	must(t, os.Rename(f.origin, root))
	f.origin = root
	p := f.publish(t)
	l := &restoreLab{membershipLab: membershipStart(t, f, p)}
	head := p.release.Result
	acquired, _, _ := inviteIncrement(t, f, f.publisher, head, p.receipt, root, "refs/heads/local", f.author)
	start, err := acquired.Read(ctx)
	must(t, err)
	_, result, err := f.publisher.Receive(ctx, acquired, start.Generation, f.author, nil)
	must(t, err)
	if result.Checkpoint != head || result.Digest != p.audit {
		t.Fatal("source did not independently verify genesis")
	}
	l.dirs = [restoreRoles]string{acquired.Dir, private(t), private(t), private(t), private(t)}
	l.j.Images = restoreBootstrap(t, l.dirs[restoreAdmin], l.j.Images, l.j.Anchor)
	info, err := os.Stat(root)
	must(t, err)
	pin := datajournal.Pin{Binding: head.Binding, Checkout: acquired.Pin.Checkout, Branch: acquired.Pin.Branch}
	h := &incrementHost{f: f, root: info, pin: pin, readAllowed: true, administration: l.j}
	l.host = h
	// One clock tick for the clean backup, including the permission slot.
	h.clock, err = now(ctx)
	must(t, err)
	dataSlot, permissionSlot := &witness{}, &witness{}
	store, anchor, err := journalstore.Data(l.dirs[restoreData], dataSlot)
	must(t, err)
	data := datajournal.Journal{Host: h, Pin: pin, Store: store, Anchor: anchor}
	_, err = data.Create(ctx)
	must(t, err)
	decisions := newDecisionJournal(t, h, data, acquired)
	decisions.Images = restoreBootstrap(t, l.dirs[restoreDecision], decisions.Images, decisions.Anchor)
	l.slots = [restoreRoles]*witness{acquired.Anchor.(*witness), l.j.Anchor.(*witness), dataSlot, decisions.Anchor.(*witness), permissionSlot}
	publisher, err := datapublish.Open(ctx, datapublish.Config{Binding: f.cfg.Binding, Root: f.cfg.Root, PointHelper: f.cfg.PointHelper,
		PointPin: f.cfg.PointPin, AgeDir: f.cfg.AgeDir, Bundle: f.publisher.data, Limits: limits(), Now: h.Now})
	must(t, err)
	w := &l.w
	*w = incrementalWriter{reader: f.publisher, acquisition: acquired, decisions: decisions, member: f.author, writer: l.writer, publisher: publisher}
	approval := bindSource(t, w, h, p)
	l.permission = &restorePermission{sourcePermission: approval}
	g := w.permission
	g.Host = l.permission
	// Preserve the real Gate.Bind result, including physical Git identities.
	raw, err := g.Store.Load(ctx)
	must(t, err)
	bound, err := g.Anchor.Load(ctx)
	must(t, err)
	g.Store, g.Anchor, err = journalstore.Data(l.dirs[restoreGrants], permissionSlot)
	must(t, err)
	must(t, g.Store.CompareAndSwap(ctx, datajournal.Seal{}, bound, raw))

	// The backup already includes this accepted work. A one-shot guard
	// will subsequently protect it, without moving either Git ref.
	l.tip = incrementSource(t, f, "Previously accepted work in the restore rehearsal")
	l.manual, _ = h.authorize(t, w, head, l.tip)
	must(t, decisions.Protected().Host.CheckDecision(ctx, pin, l.manual))
	h.automaticGrant = hash([]byte(nonce()))
	l.ordinary, _ = h.authorize(t, w, head, l.tip)
	l.automatic = bindinggate.Request{ID: h.automaticGrant, Mode: bindinggate.Automatic, Action: bindinggate.Synchronize,
		Tip: l.tip.String(), Expires: l.ordinary.Authority.Expires}
	approval.grant = l.automatic
	l.permission.retire[0] = l.automatic.ID
	must(t, g.Grant(ctx, l.automatic))
	must(t, g.Preflight(ctx, l.automatic))
	must(t, decisions.CheckDecision(ctx, pin, l.ordinary))
	must(t, decisions.CheckReplay(ctx, pin, l.replay()))
	return l
}

func (l *restoreLab) replay() datajournal.Replay {
	base := l.genesis.release.Result.Tip
	return datajournal.Replay{Base: base, Tip: l.tip.String(), Onto: base}
}

// Reject a real encrypted pack in the local receiver before its ref CAS.
// The sender must retain possible exposure and the entire guarded range.
func (l *restoreLab) expose(t *testing.T) {
	t.Helper()
	l.host.clock = 0 // resume real lab time through the native handoff
	ctx, w, head := t.Context(), &l.w, l.genesis.release.Result
	g := w.permission
	must(t, g.Revoke(ctx, l.automatic.ID))
	if err := g.Preflight(ctx, l.automatic); !errors.Is(err, bindinggate.ErrDenied) {
		t.Fatal("withdrawn automatic grant remained active")
	}
	l.host.automaticGrant = ""
	d := guardedDecision(head)
	req, export := l.host.authorizeDecision(t, w, head, l.tip, d)
	l.permission.grant = bindinggate.Request{ID: req.Authority.Grant, Decision: d.ID, Tip: req.Tip, Mode: bindinggate.Guarded,
		Action: bindinggate.Publish, Expires: req.Authority.Expires}
	l.permission.retire[1] = req.Authority.Grant
	must(t, g.Grant(ctx, l.permission.grant))
	data, err := w.decisions.Data.Read(ctx)
	must(t, err)
	prepared, draft, err := w.prepare(ctx, data.Generation, req, export)
	must(t, err)
	tx, err := localbare.Open(ctx, w.reader.bare, w.reader.dst, w.reader.identity)
	must(t, err)
	receiver := &membershipTransport{Transport: tx, corrupt: true}
	handle := hash([]byte(nonce()))
	report, err := w.handoff(ctx, prepared, draft, receiver, handle)
	if !errors.Is(err, outergit.ErrUncertain) || receiver.calls != 1 || !errors.Is(receiver.rejected, outergit.ErrInvalid) ||
		report.Dispatch != outergit.TransferPossible || report.ExactReadback || !report.Local.Closed || report.Local.CASAttempted {
		t.Fatalf("expected a single terminal quarantine rejection: %v", err)
	}
	must(t, g.Revoke(ctx, req.Authority.Grant))
	pending, err := w.decisions.Data.Read(ctx)
	must(t, err)
	held, err := w.decisions.Read(ctx)
	must(t, err)
	a := pending.Last()
	if a.Phase != datajournal.Unknown || a.Dispatch.Handle != handle || a.Dispatch.At == 0 || a.View.Head != head ||
		a.Child.Head.Commit != report.Tip || a.Request != req || held.Hold.Request != req || held.Hold.Decision != d ||
		held.Hold.Base != head.Tip || held.Hold.Tip != req.Tip {
		t.Fatal("lost guarded exposure")
	}
	// A local rejection and the same independently audited parent cannot
	// close the transfer. Record the freeze and refuse the writer pause.
	scope := membershipDigest("unsettled transfer", l.genesis.release, l.genesis.receipt, report, handle,
		req.Attempt, a.Child.Operation, held.Generation, pending.Generation, l.permission.retire)
	x, err := l.observer.membershipCompare(ctx, t, policychange.Mandate{Attempt: nonce(), Scope: scope, Expires: l.f.expires - 60}, head, l.genesis.audit)
	must(t, err)
	if x.Head != head || x.Observed < a.Dispatch.At || x.Digest == "" {
		t.Fatal("missing independent comparison after rejection")
	}
	freeze := adminjournal.Freeze{ID: nonce(), Parent: head, Scope: membershipDigest("freeze", scope, x)}
	l.state, err = l.j.Freeze(ctx, l.state.Generation, freeze, membershipVerify(l.f.publisher, l.state, head, freeze))
	must(t, err)
	checkUnsettledFreeze(t, l.host, w.decisions.Data)
	s, err := l.j.Read(ctx)
	must(t, err)
	_, err = l.j.PrepareAuthorization(ctx, s.Generation, adminjournal.Approval{}, func(context.Context, adminjournal.State, adminjournal.Approval) error {
		t.Fatal("administrative preparation reached verification before the pause")
		return ErrTrust
	})
	if !errors.Is(err, adminjournal.ErrBlocked) {
		t.Fatalf("unresolved transfer did not block the authorization path: %v", err)
	}
	s, err = l.j.Read(ctx)
	must(t, err)
	retained, err := w.decisions.Data.Read(ctx)
	must(t, err)
	guard, err := w.decisions.Read(ctx)
	must(t, err)
	if !s.Frozen() || len(s.Changes) != 0 || !slices.Equal(s.Spent, l.f.spent) || s.Floor != head ||
		retained.Last() != a || guard.Hold != held.Hold {
		t.Fatal("unsettled transfer allowed a new administrative change")
	}
}

func (l *restoreLab) restrict(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	data, err := l.w.decisions.Data.Read(ctx)
	must(t, err)
	if len(data.Attempts) != 0 {
		t.Fatal("admission requires a separate quiescent writer")
	}
	// Consume a real enrollment proof under a writer freeze. Stop before
	// dispatch. Only a private fault vector sees the signed A2 candidate.
	c := l.membershipReview(t, true)
	s, i := l.state, c.intent
	if len(s.Stops) != 1 || s.Stops[0].PausedAt == 0 {
		t.Fatal("missing writer pause before admission")
	}
	x, err := l.observer.membershipCompare(ctx, t, i.Mandate, s.Floor, s.Audit)
	must(t, err)
	approval := adminjournal.Approval{Operation: nonce(), Attempt: membershipAttempt(i.Mandate, i.Authorization), Parent: s.Floor,
		Authorization: i.Authorization, Proposed: c.proposed, Proofs: c.proofs, Fresh: i.OnAbandon, Independent: x}
	l.state, err = l.j.PrepareAuthorization(ctx, s.Generation, approval, membershipVerify(l.f.publisher, s, s.Floor, approval))
	must(t, err)
	if !l.state.Frozen() || len(l.state.Changes) != 1 || len(c.proofs) != 1 || !slices.Equal(l.state.Spent, append(slices.Clone(l.f.spent), c.proofs[0].Nonce)) ||
		l.state.Changes[0].DispatchedAt != 0 || l.state.Floor != l.genesis.release.Result {
		t.Fatal("missing consumed proof or unexpected authorization dispatch")
	}
	j, r := l.w.acquisition, l.w.reader
	before, err := j.Read(ctx)
	must(t, err)
	_, err = j.Receive(ctx, before.Generation, func(ctx context.Context, floor wire.RestrictiveFloor, k clonejournal.Keep) (clonejournal.Audit, error) {
		receiver, err := r.profile.NewReceiver(ctx, r.wirePin(), limits(), floor)
		if err != nil {
			return clonejournal.Audit{}, err
		}
		walk := inbound{receiver: receiver, keep: k, floor: floor.Sequence, cursor: floor.Sequence}
		line := append(slices.Clone(l.line), outergit.Entry{ID: i.Authorization.Commit, Parent: s.Floor.Commit, Envelope: c.a})
		for _, entry := range line {
			if err := walk.step(ctx, entry); err != nil {
				return clonejournal.Audit{}, err
			}
		}
		return clonejournal.Audit{}, ErrAudit // interrupt the scan after Keep
	})
	if !errors.Is(err, clonejournal.ErrInvalid) {
		t.Fatal("failed scan produced a live observation")
	}
	after, err := j.Read(ctx)
	must(t, err)
	if !after.RefreshRequired || after.Observed != before.Observed || len(after.Holds) != 1 || after.Holds[0] != membershipHold(i.Authorization) {
		t.Fatal("lost authenticated restriction")
	}
	must(t, r.CheckHead(ctx, s.Floor))
}
