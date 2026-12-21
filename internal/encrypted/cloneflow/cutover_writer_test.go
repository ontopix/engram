//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bindinggate"
	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/datapublish"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/install"
	"github.com/ontopix/engram/internal/encrypted/journalstore"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
)

// Before acquisition the operator fixes the exact installation, approved
// parent, recipient/signing pair and single-use grant. The next local commit
// and its E6 request are sealed before the first publication observation.
type cutoverPermit struct {
	Pin                          datajournal.Pin
	Parent                       evidence.Checkpoint
	Authority                    datajournal.Authority
	Receipt, Journal, Capability string
}

func (s cutoverState) validFlight() bool {
	p, req, flight := s.Permit, s.Decision, s.Flight
	if s.Phase < cutoverPilot {
		return p == (cutoverPermit{}) && req == (datajournal.Request{}) && flight == (datajournal.Attempt{})
	}
	if p.Parent != s.Seed.Head || p.Pin.Binding != p.Parent.Binding || p.Pin.Checkout == "" ||
		p.Pin.Branch != "refs/heads/local" || p.Receipt != hash(s.Reply) || p.Journal == "" || p.Capability == "" ||
		p.Authority.Member != s.Seed.Writers[0] || p.Authority.Writer != s.Seed.Signers[0] ||
		p.Authority.Grant == "" || p.Authority.MaxAttempts != 1 || !p.Authority.Automatic ||
		p.Authority.Expires <= 0 || p.Authority.Expires > s.Seed.PolicyExpires {
		return false
	}
	if s.Phase == cutoverPilot {
		return req == (datajournal.Request{}) && flight == (datajournal.Attempt{})
	}
	if req.Authority != p.Authority || req.Mode != datajournal.Ordinary || req.Attempt == "" ||
		req.RetryOf != "" || req.Tip == "" || req.Tip == p.Parent.Tip || req.Decision != (datajournal.Decision{}) {
		return false
	}
	if s.Phase == cutoverBound {
		return flight == (datajournal.Attempt{})
	}
	c := flight.Child
	return flight.Phase == datajournal.Unknown && flight.Request == req && flight.Number == 1 &&
		flight.Dispatch.At >= flight.PreparedAt && flight.PreparedAt > 0 && flight.Dispatch.Handle != "" &&
		flight.View.Head == p.Parent && flight.View.Audit == s.Seed.Audit &&
		flight.View.Member == p.Authority.Member && flight.View.Writer == p.Authority.Writer &&
		c.Writer == p.Authority.Writer && c.Operation != "" && c.Parent == p.Parent.Commit && c.Previous == p.Parent.Record &&
		c.Head.Binding == p.Parent.Binding && c.Head.Sequence == 4 && c.Head.Tip == req.Tip &&
		c.Range.Base == p.Parent.Tip && c.Range.Tip == req.Tip && flight.Receipt == (datajournal.Receipt{})
}

// A view is not an administrative journal that can be passed to another
// writer. Its capability is process-local. Only its digest survives a crash.
type cutoverAccess struct {
	operator                      cutoverAuthority
	admin                         adminjournal.Journal
	reader                        *Reader
	cfg                           Config
	permit                        cutoverPermit
	destination, disk, capability string
	slot                          *witness
	pilot                         bool
}

// Opening the reader already inspects the pinned service. Verify the real
// signing seed and age identity locally before even that first inspection.
func cutoverCredentials(ctx context.Context, age *ageprovider.Provider, keys additionalWriter, member, signer string) error {
	if age == nil || len(keys.signing) != ed25519.PrivateKeySize ||
		keys.material.Grant != (evidence.Grant{Recipient: member, Access: "writer"}) {
		return ErrTrust
	}
	derived := ed25519.NewKeyFromSeed(keys.signing.Seed())
	defer clear(derived)
	if !derived.Equal(keys.signing) || hash(derived.Public().(ed25519.PublicKey)) != signer {
		return ErrTrust
	}
	recipient, err := age.Recipient(ctx, keys.material.Identity)
	if err != nil || hash([]byte(recipient)) != member {
		return ErrTrust
	}
	return ctx.Err()
}

func cutoverOpen(t *testing.T, a cutoverAuthority, s cutoverState, cfg Config, admin adminjournal.Journal,
	keys additionalWriter, open func(context.Context, Config) (*Reader, error)) (*cutoverAccess, error) {
	t.Helper()
	ctx := t.Context()
	current, err := a.read(ctx)
	if err != nil || !reflect.DeepEqual(current, s) || cfg.Binding != s.Seed.Head.Binding ||
		cfg.Identity != s.Seed.Physical || open == nil || time.Now().Unix() >= s.Seed.PolicyExpires-65 {
		return nil, ErrTrust
	}
	n, parent, receipt := 0, s.Seed.Head, hash(s.Reply)
	if s.Phase == cutoverLive {
		n, parent, receipt = 1, s.Pilot.Head, s.Pilot.Audit
	} else if s.Phase != cutoverSwitched {
		return nil, ErrTrust
	}
	age, err := ageprovider.Open(ctx, cfg.AgeDir)
	if err != nil || cutoverCredentials(ctx, age, keys, s.Seed.Writers[n], s.Seed.Signers[n]) != nil {
		return nil, ErrTrust
	}
	cfg.Scratch = private(t)
	reader, err := open(ctx, cfg)
	if err != nil {
		return nil, err
	}
	g := &cutoverAccess{operator: a, admin: admin, reader: reader, cfg: cfg, destination: filepath.Join(private(t), "writer"),
		disk: private(t), slot: &witness{}, capability: nonce(), pilot: s.Phase == cutoverSwitched}
	id, err := checkout.DestinationID(g.destination)
	must(t, err)
	g.permit = cutoverPermit{Parent: parent, Receipt: receipt, Journal: hash([]byte(g.disk)), Capability: hash([]byte(g.capability)),
		Pin: datajournal.Pin{Binding: cfg.Binding, Branch: "refs/heads/local", Checkout: id},
		Authority: datajournal.Authority{Grant: hash([]byte(nonce())), Limits: hash([]byte("one local synthetic D")),
			Member: s.Seed.Writers[n], Writer: s.Seed.Signers[n], Automatic: true, MaxAttempts: 1,
			Freshness: datajournal.Continuity, Expires: s.Seed.PolicyExpires - 65}}
	if g.pilot {
		next := s
		next.Phase, next.Permit = cutoverPilot, g.permit
		must(t, a.advance(ctx, s, next))
	}
	return g, nil
}

func (g *cutoverAccess) check(ctx context.Context, keys additionalWriter, p cutoverPermit, req datajournal.Request) error {
	s, err := g.operator.read(ctx)
	if err != nil || p != g.permit || p.Capability != hash([]byte(g.capability)) || g.capability == "" ||
		p.Journal != hash([]byte(g.disk)) || p.Pin.Binding != g.reader.binding || s.Seed.Physical != g.reader.identity ||
		p.Pin.Binding != s.Seed.Head.Binding || g.cfg.Binding != p.Pin.Binding || g.cfg.Identity != s.Seed.Physical ||
		time.Now().Unix() >= p.Authority.Expires {
		return ErrTrust
	}
	if g.pilot {
		if p != s.Permit || s.Phase != cutoverPilot && s.Phase != cutoverBound || req != s.Decision {
			return ErrTrust
		}
	} else if s.Phase != cutoverLive || !s.allows(p.Pin.Destination, p.Authority.Member) ||
		p.Authority.Member != s.Seed.Writers[1] || p.Authority.Writer != s.Seed.Signers[1] ||
		p.Parent != s.Pilot.Head || p.Receipt != s.Pilot.Audit {
		return ErrTrust
	}
	if req != (datajournal.Request{}) && req.Authority != p.Authority {
		return ErrTrust
	}
	if cutoverCredentials(ctx, g.reader.age, keys, p.Authority.Member, p.Authority.Writer) != nil {
		return ErrTrust
	}
	state, err := g.admin.Read(ctx)
	want := adminjournal.Member{Recipient: p.Authority.Member, Writer: p.Authority.Writer}
	if err != nil || state.Frozen() || state.Floor != s.Seed.Head || state.TimeFloor > time.Now().Unix() ||
		membershipDigest("cutover policy", state.Active) != s.Seed.Roster || !slices.Contains(state.Active.Members, want) {
		return ErrTrust
	}
	return ctx.Err()
}

// The E6 checks run before Build can observe and again at final handoff.
// Keep the original checkout, administrative and E7 physical grant checks.
type cutoverHost struct {
	transfer *cutoverTransfer
	*incrementHost
	view     *cutoverAccess
	writer   *incrementalWriter
	approved datajournal.Request
	signed   int
	tip      gitraw.OID
}

// A reserved pilot may prepare without a dispatcher only while its E6
// journal is empty. Once prepared, even the ordinary handoff entry point
// must have the dedicated one-shot transport installed by send.
func (h *cutoverHost) dispatchReady(ctx context.Context) bool {
	if !h.view.pilot {
		return true
	}
	if x := h.transfer; x != nil {
		return x.host == h && x.prepared.Request == h.approved && x.calls == 0
	}
	s, err := h.writer.decisions.Data.Read(ctx)
	return err == nil && len(s.Attempts) == 0
}

type cutoverGate struct {
	bindinggate.Host
	pilot *cutoverHost
}

func (g cutoverGate) Authorize(ctx context.Context, c bindinggate.Check) error {
	if c.Step == bindinggate.Use && !g.pilot.dispatchReady(ctx) {
		return ErrTrust
	}
	return g.Host.Authorize(ctx, c)
}

func (h *cutoverHost) CheckDecision(ctx context.Context, pin datajournal.Pin, r datajournal.Request) error {
	g, w := h.view, h.writer
	if !h.dispatchReady(ctx) || pin != g.permit.Pin || r != h.approved || r != h.request || r.Authority != g.permit.Authority ||
		w.reader != g.reader || w.acquisition.Pin.Grant != w.member.Grant || w.member.Grant != h.f.author.Grant ||
		!bytes.Equal(w.member.Identity, h.f.author.Identity) || hash(w.writer) != r.Authority.Writer ||
		g.check(ctx, additionalWriter{h.f.writer, w.member}, g.permit, r) != nil {
		return ErrTrust
	}
	if err := h.incrementHost.CheckDecision(ctx, pin, r); err != nil {
		return err
	}
	if h.transfer != nil {
		return h.transfer.authorize(ctx)
	}
	return nil
}

// D2 must use the separately reopened, read-only controller. Only the live
// successor may reconcile through the original publishing host.
func (h *cutoverHost) CheckObservation(ctx context.Context, pin datajournal.Pin, i datajournal.Intent) error {
	if h.view.pilot || i.View.Head != h.view.permit.Parent || h.CheckDecision(ctx, pin, i.Request) != nil {
		return ErrTrust
	}
	return h.incrementHost.CheckObservation(ctx, pin, i)
}

// Nothing that consumes an invitation, reads Git, signs or dispatches is
// reachable through this entry point until the supplied keys pass preflight.
func (g *cutoverAccess) launch(ctx context.Context, keys additionalWriter, p cutoverPermit, run func() error) error {
	if err := g.check(ctx, keys, p, datajournal.Request{}); err != nil {
		return err
	}
	return run()
}

func (g *cutoverAccess) install(t *testing.T, keys additionalWriter) (*cutoverHost, datajournal.State) {
	t.Helper()
	ctx, p, cfg := t.Context(), g.permit, g.cfg
	var h *cutoverHost
	var state datajournal.State
	err := g.launch(ctx, keys, p, func() error {
		b := &fixture{cfg: cfg, publisher: g.reader, origin: g.destination, writer: keys.signing, author: keys.material, expires: p.Authority.Expires + 65}
		j, order, invitation := inviteIncrement(t, b, g.reader, p.Parent, p.Receipt, g.destination, p.Pin.Branch, b.author)
		start, err := j.Read(ctx)
		if err != nil || j.Pin.Checkout != p.Pin.Checkout || j.Pin.Grant != keys.material.Grant ||
			g.check(ctx, keys, p, datajournal.Request{}) != nil {
			return ErrTrust
		}
		s, got, err := g.reader.Receive(ctx, j, start.Generation, keys.material, nil)
		if err != nil || got.Data == nil || got.Checkpoint != p.Parent || !exactObservation(s, got) {
			return ErrAudit
		}
		approval := install.Approval{Pin: j.Pin, Observed: s.Observed, Destination: g.destination, Attempt: nonce(),
			Operation: got.Data.OperationID(), Range: got.Data.Range(), Expires: order.expires}
		_, err = install.Install(ctx, j, s.Generation, got.Data, approval, func(ctx context.Context) (install.Approval, error) {
			if _, e := order.match(g.reader, j.Pin, invitation); e != nil || g.check(ctx, keys, p, datajournal.Request{}) != nil {
				return install.Approval{}, ErrTrust
			}
			return approval, g.reader.Recheck(ctx, got, keys.material, time.Now().Unix())
		})
		if err != nil {
			return err
		}
		fd := cutoverLock(t, g.destination)
		root, err := fd.Stat()
		must(t, err)
		base := &incrementHost{f: b, root: root, pin: p.Pin, readAllowed: true, administration: g.admin, automaticGrant: p.Authority.Grant}
		h = &cutoverHost{incrementHost: base, view: g}
		store, anchor, err := journalstore.Data(g.disk, g.slot)
		must(t, err)
		log := datajournal.Journal{Host: h, Pin: p.Pin, Store: store, Anchor: anchor}
		state, err = log.Create(ctx)
		must(t, err)
		publisher, err := datapublish.Open(ctx, datapublish.Config{Binding: cfg.Binding, Root: cfg.Root, PointHelper: cfg.PointHelper,
			PointPin: cfg.PointPin, AgeDir: cfg.AgeDir, Bundle: g.reader.data, Limits: limits(), Now: base.Now})
		must(t, err)
		permission := bindinggate.Request{ID: p.Authority.Grant, Mode: bindinggate.Automatic, Action: bindinggate.Synchronize,
			Tip: p.Parent.Tip, Expires: p.Authority.Expires}
		installation, gate := bindInstalled(t, cfg, j, g.destination, permission)
		must(t, gate.Grant(ctx, permission))
		if g.pilot {
			gate.Host = cutoverGate{Host: installation, pilot: h}
		}
		h.writer = &incrementalWriter{reader: g.reader, acquisition: j, decisions: newDecisionJournal(t, base, log, j), member: b.author,
			writer: b.writer.Public().(ed25519.PublicKey), publisher: publisher, permission: &gate}
		tip := incrementSource(t, b, "Private update by an authorized restored writer")
		h.tip = tip
		local, err := managedread.Open(ctx, g.destination)
		must(t, err)
		line, err := local.AuditAccepted(ctx)
		must(t, err)
		if line.Validation.HasErrors() || line.Tip != tip.String() || len(line.Audits) < 2 || line.Audits[len(line.Audits)-2].Candidate != p.Parent.Tip {
			return ErrAudit
		}
		installation.accepted = line.Tip
		return nil
	})
	must(t, err)
	return h, state
}
