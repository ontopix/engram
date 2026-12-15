//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/ontopix/engram/internal/encrypted/bindinggate"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/datapublish"
	"github.com/ontopix/engram/internal/encrypted/decisionhold"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// One synthetic writer under the host's shared operation lock. A new
// instance can reconcile a lost acknowledgment without a signing capability.
// Every continuity-level publication consults the decision journal.
// Only an explicitly enrolled writer can attempt a post-commit update.
type incrementalWriter struct {
	reader      *Reader
	acquisition clonejournal.Journal
	decisions   decisionhold.Journal
	member      Material
	writer      ed25519.PublicKey
	publisher   *datapublish.Publisher
	sign        wire.RecordSigner
	permission  *bindinggate.Gate
}

type preparedIncrement struct {
	parent   Result
	handle   *datapublish.Prepared
	proposal datajournal.Proposal
}

func (w *incrementalWriter) bound() bool {
	if w == nil || w.reader == nil || w.decisions.Data.Host == nil || w.decisions.Images == nil || w.decisions.Anchor == nil || w.decisions.Inspect == nil {
		return false
	}
	a, d := w.acquisition.Pin, w.decisions.Data.Pin
	return a.Binding == w.reader.binding && a.Binding == d.Binding && a.Branch == d.Branch &&
		a.Checkout == d.Checkout && !a.Creation && a.Grant == w.member.Grant && a.Grant.Access == "writer"
}

// A guarded decision and a post-commit permission require different
// physical grants. Each check shares the publication clock.
func (w *incrementalWriter) permitted(ctx context.Context, req datajournal.Request, clock *transferClock) bool {
	if req.Mode == datajournal.Ordinary && !req.Authority.Automatic {
		return req.Decision == (datajournal.Decision{})
	}
	g := w.permission
	if g == nil || clock == nil || g.Pin.Target != w.decisions.Data.Pin || g.Pin.Identity != w.reader.identity {
		return false
	}
	check := bindinggate.Request{ID: req.Authority.Grant, Tip: req.Tip, Expires: req.Authority.Expires}
	switch {
	case req.Mode == datajournal.Ordinary && req.Authority.Automatic && req.Decision == (datajournal.Decision{}):
		check.Mode, check.Action = bindinggate.Automatic, bindinggate.Synchronize
	case req.Mode == datajournal.Guarded && !req.Authority.Automatic:
		check.Mode, check.Action, check.Decision = bindinggate.Guarded, bindinggate.Publish, req.Decision.ID
	default:
		return false
	}
	return g.PreflightObserved(ctx, check, clock.observe) == nil
}

// A separate initial read establishes an invited writer. Only a
// dedicated read or reconciliation may try to resolve a prior hold.
func (w *incrementalWriter) eligible(ctx context.Context, parent *Result) error {
	if !w.bound() {
		return ErrTrust
	}
	s, e := w.acquisition.Read(ctx)
	if e != nil || s.Receiving || s.RefreshRequired || s.Pending != (clonejournal.PendingAudit{}) ||
		len(s.Holds) != 0 || s.Conflict.Kind != "" || s.Observed.At == 0 || s.Observed.Head.Target != "" ||
		s.Installation.Attempt != "" && s.Installation.CompletedAt == 0 || parent != nil && !exactObservation(s, *parent) {
		return ErrTrust
	}
	at, e := w.decisions.Data.Host.Now(ctx)
	if e != nil || at < s.TimeFloor || at >= s.Observed.PolicyExpires {
		return ErrTrust
	}
	return nil
}

// The full authorization is in the host journal. Commit to its immutable
// inputs separately from the ciphertext and from any authorization to retry.
func incrementScope(pin datajournal.Pin, r datajournal.Request, view datajournal.View, span datajournal.Span) (string, error) {
	// Only the explicit non-secret projection has a JSON representation.
	fields := struct {
		Domain  string
		Pin     datajournal.Pin
		Request datajournal.Request
		View    datajournal.View
		Span    datajournal.Span
	}{"engram-lab-data-attempt-v1", pin, r, view, span}
	raw, err := json.Marshal(fields)
	if err != nil {
		return "", ErrTrust
	}
	return hash(raw), nil
}

func (w *incrementalWriter) observe(ctx context.Context) (Result, *auditTrail, error) {
	if !w.bound() {
		return Result{}, nil, ErrTrust
	}
	before, err := w.acquisition.Read(ctx)
	if err != nil {
		return Result{}, nil, ErrTrust
	}
	var trail *auditTrail
	s, got, err := w.reader.receive(ctx, w.acquisition, before.Generation, w.member, nil, &trail)
	if err != nil {
		return Result{}, nil, err
	}
	if got.Data == nil || trail == nil || !exactObservation(s, got) || int64(len(trail.entries)) != got.Checkpoint.Sequence ||
		len(trail.positions) != len(trail.entries) {
		return Result{}, nil, ErrAudit
	}
	return got, trail, nil
}

func exactObservation(s clonejournal.State, r Result) bool {
	return !s.Receiving && !s.RefreshRequired && s.Conflict.Kind == "" && len(s.Holds) == 0 && s.Pending == (clonejournal.PendingAudit{}) &&
		s.Observed.At > 0 && s.Observed.Head == r.Checkpoint && s.Observed.Digest == r.Digest && s.Observed.PolicyExpires == r.Expires &&
		s.TimeFloor < r.Expires && r.Checkpoint.Target == ""
}

// prepare performs all local preflight checks before the first observation.
// Export and signing occur only against this freshly authenticated parent.
func (owner *incrementalWriter) prepare(ctx context.Context, g uint64, r datajournal.Request,
	export func(context.Context, evidence.Checkpoint) (*bundle.Verified, error)) (datajournal.State, *preparedIncrement, error) {
	if !owner.bound() {
		return datajournal.State{}, nil, ErrTrust
	}
	w := *owner
	clock := &transferClock{Host: w.decisions.Data.Host}
	w.decisions.Data.Host = clock
	if w.publisher == nil || len(w.writer) != ed25519.PublicKeySize || w.sign == nil || export == nil ||
		r.Authority.Freshness != datajournal.Continuity || r.Authority.Member != w.member.Grant.Recipient ||
		r.Authority.Writer != hash(w.writer) || !w.permitted(ctx, r, clock) {
		return datajournal.State{}, nil, ErrTrust
	}
	if err := w.eligible(ctx, nil); err != nil {
		return datajournal.State{}, nil, err
	}
	var draft *preparedIncrement
	build := func(ctx context.Context, pin datajournal.Pin, req datajournal.Request) (datajournal.Proposal, error) {
		var zero datajournal.Proposal
		if pin != w.decisions.Data.Pin || req != r || !w.permitted(ctx, req, clock) || w.eligible(ctx, nil) != nil {
			return zero, ErrTrust
		}
		parent, trail, e := w.observe(ctx)
		if e != nil {
			return zero, e
		}
		// Even a policy-only change invalidates a guarded base. Stop
		// before exporting local changes or signing a new record.
		if req.Mode == datajournal.Guarded && req.Decision.Base != parent.Checkpoint {
			return zero, datajournal.ErrBase
		}
		v := datajournal.View{Head: parent.Checkpoint, PolicyExpires: parent.Expires, Member: w.member.Grant.Recipient,
			Writer: trail.activeWriter, EpochKey: trail.epochKey, Audit: parent.Digest}
		if v.Writer != req.Authority.Writer || v.EpochKey == "" {
			return zero, ErrTrust
		}
		src, e := export(ctx, v.Head)
		if e != nil || src == nil || src.Range().Tip.String() != req.Tip {
			return zero, ErrAudit
		}
		equal := v.Head.Tip == req.Tip
		var span datajournal.Span
		if !equal {
			span, e = datajournal.RangeOf(src.Range())
			if e != nil || span.Base != v.Head.Tip {
				return zero, ErrAudit
			}
		}
		scope, e := incrementScope(pin, req, v, span)
		if e != nil {
			return zero, e
		}
		h, e := w.publisher.Prepare(ctx, datapublish.Input{Parent: v.Head, Destination: w.reader.dst, Line: trail.entries,
			Grant: w.member.Grant, Identity: w.member.Identity, Writer: w.writer, Retired: w.member.Retired, Source: src,
			Attempt: req.Attempt, Scope: scope, Expires: req.Authority.Expires, SignData: w.sign})
		if equal && e == datapublish.ErrNoChanges && h == nil {
			return datajournal.Proposal{View: v}, nil
		}
		if e != nil || h == nil || equal {
			return zero, ErrAudit
		}
		proposal, e := projectIncrement(pin, req, v, h.Metadata())
		if e != nil || proposal.Child.Range != span {
			return zero, ErrAudit
		}
		draft = &preparedIncrement{parent: parent, handle: h, proposal: proposal}
		return proposal, nil
	}
	var state datajournal.State
	var err error
	if r.Mode == datajournal.Guarded {
		s, e := w.decisions.Read(ctx)
		if e != nil {
			return datajournal.State{}, nil, e
		}
		state, err = w.decisions.Prepare(ctx, s.Generation, g, r, build)
	} else {
		state, err = w.decisions.Protected().Prepare(ctx, g, r, build)
	}
	if err != nil {
		return datajournal.State{}, nil, err
	}
	return state, draft, nil
}

func projectIncrement(pin datajournal.Pin, req datajournal.Request, v datajournal.View, i datapublish.Intent) (datajournal.Proposal, error) {
	span, err := datajournal.RangeOf(i.Range)
	if err != nil {
		return datajournal.Proposal{}, ErrAudit
	}
	scope, err := incrementScope(pin, req, v, span)
	if err != nil || i.Scope != scope || i.Attempt != req.Attempt || i.Expires != req.Authority.Expires || i.Parent != v.Head ||
		i.Writer != v.Writer || i.Member != v.Member || i.PolicyExpires != v.PolicyExpires || i.EpochFingerprint != v.EpochKey ||
		i.Result.Tip != req.Tip || i.Result.Tip != span.Tip || span.Base != v.Head.Tip {
		return datajournal.Proposal{}, ErrTrust
	}
	child := datajournal.Child{Parent: i.Parent.Commit, Previous: i.Parent.Record, Head: i.Result,
		Writer: i.Writer, Operation: i.Operation, Range: span}
	// Fixed-width validated private identifiers under a distinct domain.
	digest := hash([]byte("engram-increment-proof-v1\x00" + scope + i.Result.Commit + i.Result.Record + i.Operation))
	return datajournal.Proposal{View: v, Child: child, Audit: digest}, nil
}

// receipt matches both parent links and the first child at the original
// height. All later authenticated data headers participate in the count.
// A competitor needs independent transfer closure outside this adapter.
func (t *auditTrail) receipt(i datajournal.Intent, observed Result) (datajournal.Receipt, error) {
	var zero datajournal.Receipt
	parent, head := i.View.Head, observed.Checkpoint
	n := parent.Sequence
	if t == nil || n < 3 || n >= int64(len(t.positions)) || int64(len(t.positions)) != head.Sequence ||
		t.positions[n-1].head != parent || t.positions[len(t.positions)-1].head != head ||
		len(t.entries) != len(t.positions) || observed.Data == nil {
		return zero, ErrChanged
	}
	x := t.positions[n]
	signed, err := wire.ParseRecord(t.entries[n].Record)
	if err != nil || signed.Parent != parent.Commit || signed.Previous != parent.Record {
		return zero, ErrAudit
	}
	child := datajournal.Child{Parent: signed.Parent, Previous: signed.Previous, Head: x.head, Writer: x.writer, Operation: x.operation}
	if signed.Kind == wire.Data {
		child.Range, err = datajournal.RangeOf(x.span)
		if err != nil {
			return zero, ErrAudit
		}
	} else if signed.Kind != wire.Authorize {
		return zero, ErrAudit
	}
	count := 0
	for _, position := range t.positions {
		if position.operation == i.Child.Operation {
			count++
		}
	}
	sum := sha256.Sum256([]byte("engram-increment-receipt-v1\x00" + i.Attempt + i.Audit + i.Child.Operation + head.Record + observed.Digest))
	return datajournal.Receipt{Attempt: i.Attempt, Operation: i.Child.Operation, Parent: parent, Child: child,
		Head: head, Occurrences: count, PolicyExpires: observed.Expires, Audit: hex.EncodeToString(sum[:])}, nil
}

func (w *incrementalWriter) reconcile(ctx context.Context, g uint64, attempt string) (datajournal.State, error) {
	if !w.bound() {
		return datajournal.State{}, ErrTrust
	}
	return w.decisions.Protected().Reconcile(ctx, g, attempt, func(ctx context.Context, pin datajournal.Pin, i datajournal.Intent, d datajournal.Dispatch) (datajournal.Receipt, error) {
		if pin != w.decisions.Data.Pin || i.Attempt != attempt || d.At == 0 {
			return datajournal.Receipt{}, ErrTrust
		}
		got, trail, err := w.observe(ctx)
		if err != nil {
			return datajournal.Receipt{}, err
		}
		return trail.receipt(i, got)
	})
}

// A single high-water mark covers the acquisition gate, journal calls,
// private envelope release and transport verification. The enclosing
// operation is serialized. The adapter cannot transfer by observing time.
type transferClock struct {
	datajournal.Host
	high int64
}

func (c *transferClock) observe(at int64) error {
	if at <= 0 || at < c.high {
		return datajournal.ErrTime
	}
	c.high = at
	return nil
}
func (c *transferClock) Now(ctx context.Context) (int64, error) {
	at, e := c.Host.Now(ctx)
	if e != nil {
		return 0, e
	}
	return at, c.observe(at)
}

// handoff marks exposure before the encrypted envelope leaves the private
// preparer. Staging and read-back have no journal authority. The final
// transport gate must match the just-persisted attempt, even if a failure
// occurred before the compare-and-swap. Never enter this path for recovery.
func (owner *incrementalWriter) handoff(ctx context.Context, s datajournal.State, d *preparedIncrement, tx outergit.Transport, handle string) (outergit.Evidence, error) {
	zero := outergit.Evidence{Dispatch: outergit.BeforeHandoff}
	if !owner.bound() {
		return zero, ErrTrust
	}
	w := *owner
	clock := &transferClock{Host: w.decisions.Data.Host, high: s.TimeFloor}
	w.decisions.Data.Host = clock
	log := w.decisions.Protected()
	a := s.Last()
	if !w.bound() || d == nil || d.handle == nil || tx == nil || a.Phase != datajournal.Prepared ||
		a.Mode == datajournal.Guarded && a.Decision.Base != a.View.Head || a.Authority.Freshness != datajournal.Continuity ||
		a.Proposal != d.proposal || a.View.Head != d.parent.Checkpoint || a.View.Audit != d.parent.Digest ||
		a.Authority.Member != w.member.Grant.Recipient || a.Authority.Writer != hash(w.writer) {
		return zero, ErrTrust
	}
	refuse := func(reason error) (outergit.Evidence, error) {
		if clock.high > s.TimeFloor {
			if e := log.RetainTime(ctx, a.Intent, clock.high); e != nil {
				return zero, e
			}
		}
		return zero, reason
	}
	if !w.permitted(ctx, a.Request, clock) {
		return refuse(ErrTrust)
	}
	if err := w.eligible(ctx, &d.parent); err != nil {
		return refuse(err)
	}
	u := outergit.Update{Binding: w.reader.dst, Kind: outergit.Data, Expected: a.View.Head.Commit, Tip: a.Child.Head.Commit}
	var recorded datajournal.State
	env, err := d.handle.DeliverChecked(ctx, func(ctx context.Context, intent datapublish.Intent) (datapublish.Exposure, error) {
		var none datapublish.Exposure
		if intent != d.handle.Metadata() || w.eligible(ctx, &d.parent) != nil {
			return none, ErrTrust
		}
		gate := func(ctx context.Context, pin datajournal.Pin, i datajournal.Intent) (datajournal.Proposal, string, datajournal.Comparison, error) {
			var noProof datajournal.Comparison
			if i != a.Intent || pin != log.Pin {
				return datajournal.Proposal{}, "", noProof, ErrTrust
			}
			at, e := log.Host.Now(ctx)
			if e != nil || at < s.TimeFloor || w.reader.Recheck(ctx, d.parent, w.member, at) != nil || w.eligible(ctx, &d.parent) != nil {
				return datajournal.Proposal{}, "", noProof, ErrChanged
			}
			proposal, e := projectIncrement(pin, i.Request, i.View, intent)
			return proposal, handle, noProof, e
		}
		var e error
		recorded, e = log.Dispatch(ctx, s.Generation, a.Attempt, u, gate)
		if e != nil {
			return none, e
		}
		last := recorded.Last()
		if w.eligible(ctx, &d.parent) != nil {
			return none, ErrTrust
		}
		if last.Phase != datajournal.Unknown || last.Intent != a.Intent || last.Dispatch.Handle != handle {
			return none, ErrChanged
		}
		return datapublish.Exposure{Intent: intent, At: last.Dispatch.At}, nil
	}, clock.observe)
	// Seal the private delivery sample before starting transport. Persist
	// it first even if the next host reading is lower or delivery failed.
	if err != nil {
		return refuse(err)
	}
	recorded, err = log.ProtectTime(ctx, recorded.Generation, a.Attempt, clock.high)
	if err != nil {
		return zero, err
	}
	// Pure verification cannot mutate durable state. Preserve its samples
	// in the same clock, including when a later verification fails.
	verify := func(ctx context.Context, b outergit.Binding, line []outergit.Entry) error {
		parent := a.View.Head
		if b != u.Binding || int64(len(line)) < parent.Sequence || int64(len(line)) > parent.Sequence+1 {
			return ErrTrust
		}
		floor := wire.RestrictiveFloor{OID: parent.Commit, ID: parent.Record, Sequence: parent.Sequence,
			PolicyID: parent.Policy, Revision: parent.Revision, Epoch: parent.Epoch}
		at, e := log.Host.Now(ctx)
		if e != nil {
			return ErrTrust
		}
		checked, e := w.reader.audit(ctx, line, floor, w.member, at)
		if e != nil || checked.floor != parent || checked.trail == nil ||
			checked.trail.activeWriter != a.View.Writer || checked.trail.epochKey != a.View.EpochKey ||
			checked.result.Expires != a.View.PolicyExpires {
			return ErrAudit
		}
		if int64(len(line)) == parent.Sequence {
			if checked.result.Checkpoint != parent || checked.result.Digest != a.View.Audit {
				return ErrChanged
			}
			return nil
		}
		pos := checked.trail.positions[len(line)-1]
		child, e := datajournal.DataChild(parent, line[len(line)-1].Envelope, pos.writer, checked.result.Data)
		if e != nil || child != a.Child || pos.head != a.Child.Head {
			return ErrAudit
		}
		return nil
	}
	client := outergit.Client{Binding: w.reader.dst, Transport: tx, Verify: verify}
	protected := false
	report, err := client.Advance(ctx, u.Expected, func(ctx context.Context, actual outergit.Update) error {
		if actual != u || !w.bound() {
			return ErrChanged
		}
		if err := w.reader.CheckHead(ctx, a.View.Head); err != nil {
			return err
		}
		obs, e := w.acquisition.Read(ctx)
		if e != nil || !exactObservation(obs, d.parent) {
			return ErrChanged
		}
		current, e := log.Read(ctx)
		if e != nil || current.Generation != recorded.Generation || current.Last() != recorded.Last() {
			return ErrChanged
		}
		if log.Host.CheckDecision(ctx, log.Pin, a.Request) != nil || !w.permitted(ctx, a.Request, clock) {
			return ErrTrust
		}
		// The host holds the operation lock across all participating journals.
		protected = true
		checked, e := log.ProtectTime(ctx, recorded.Generation, a.Attempt, max(clock.high, obs.TimeFloor))
		if e != nil {
			return ErrTrust
		}
		recorded = checked
		return ctx.Err()
	}, env)
	// Preserve a sample taken before a staging failure or during read-back.
	// An uncertain transfer stays Unknown even if no CAS was possible.
	if clock.high > recorded.TimeFloor && (!protected || report.Dispatch == outergit.TransferPossible) {
		if _, e := log.ProtectTime(ctx, recorded.Generation, a.Attempt, clock.high); e != nil {
			if report.Dispatch == outergit.TransferPossible {
				return report, outergit.ErrUncertain
			}
			return report, ErrTrust
		}
	}
	return report, err
}
