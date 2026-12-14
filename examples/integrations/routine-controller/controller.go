package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/checker"
)

type intent struct {
	From    time.Time `json:"from"`
	Until   time.Time `json:"until"`
	Through time.Time `json:"covered_through"`
	Record  string    `json:"record"`
	SHA256  string    `json:"sha256"`
}

const (
	planned   = "planned"
	accepted  = "accepted"
	published = "published"
	sending   = "sending"
	delivered = "delivered"
)

// A replay may have replaced the local commit, or the remote already
// satisfied the intent. Preserve both IDs without asserting a rewrite.
type publication struct {
	observation
	LocalTip string `json:"confirmed_local_tip"`
}

type operation struct {
	Key         string       `json:"key"`
	Owner       string       `json:"binding"`
	Intent      intent       `json:"intent"`
	Phase       string       `json:"phase"`
	Base        observation  `json:"base"`
	Local       string       `json:"local_commit,omitempty"`
	Publication *publication `json:"publication,omitempty"`
	Delivery    *delivery    `json:"delivery,omitempty"`
}

func (op *operation) matches(s *checker.Snapshot) bool {
	record := s.Records[op.Intent.Record]
	return record != nil && digest(record.Bytes) == op.Intent.SHA256
}

// One controller per destination, stream and delivery channel. Receipts
// survive changes in routine tree, checkout, state name and owner.
type ledger struct {
	Grant        binding     `json:"grant"`
	AuthorizedAt observation `json:"authorized_at"`
	StateKey     string      `json:"state_key,omitempty"`
	Start        time.Time   `json:"start"`
	Cursor       time.Time   `json:"cursor"`
	Operations   []operation `json:"operations"`
}

type response struct {
	Outcome   string      `json:"outcome"`
	Binding   string      `json:"binding"`
	Grant     binding     `json:"grant"`
	Verified  observation `json:"verified"`
	Cursor    *time.Time  `json:"cursor,omitempty"`
	Operation *operation  `json:"operation,omitempty"`
}

func (l *ledger) last() *operation {
	if len(l.Operations) == 0 {
		return nil
	}
	return &l.Operations[len(l.Operations)-1]
}

func (l *ledger) operationKey(i intent) string {
	// The key describes the effect, independent of how it was produced.
	return fingerprint([]string{l.Grant.Destination, l.Grant.Ref, l.Grant.Stream,
		i.From.Format(time.RFC3339Nano), i.Through.Format(time.RFC3339Nano)})
}

func (l *ledger) check(host string) error {
	cursor := l.Start
	if cursor.IsZero() || l.Grant.stateKey() != l.StateKey {
		return errors.New("inconsistent named state")
	}
	for idx := range l.Operations {
		op := &l.Operations[idx]
		if op.Key != l.operationKey(op.Intent) || op.Intent.From != cursor || !op.Intent.valid() {
			return errors.New("inconsistent interval or operation key")
		}
		if op.Phase != delivered {
			if op.Phase != planned && op.Phase != accepted && op.Phase != published && op.Phase != sending {
				return errors.New("unknown operation phase")
			}
			if op != l.last() || op.Owner != fingerprint(l.Grant) {
				return errors.New("unresolved earlier operation")
			}
			break
		}
		if op.Publication == nil || op.Publication.LocalTip == "" || op.Local == "" || op.Delivery == nil || *op.Delivery != op.receipt() {
			return errors.New("missing completion evidence")
		}
		if err := op.confirm(host); err != nil {
			return err
		}
		cursor = op.Intent.Through
	}
	if cursor != l.Cursor {
		return errors.New("cursor exceeds demonstrated coverage")
	}
	return nil
}

func instant(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || t.IsZero() || !strings.HasSuffix(s, "Z") {
		return time.Time{}, errors.New("expected an explicit UTC instant ending in Z")
	}
	return t, nil
}

func (i intent) valid() bool {
	return !i.From.IsZero() && i.Through.After(i.From) && !i.Through.After(i.Until) &&
		validHash(i.SHA256) && fs.ValidPath(i.Record) && strings.HasSuffix(i.Record, ".md") &&
		path.Base(i.Record) != "README.md" && !strings.Contains("/"+i.Record, "/.") && !strings.Contains(i.Record, "\\")
}

func (l *ledger) begin(ctx context.Context, r request, e *evidence) (*operation, bool, error) {
	from, err := instant(r.from)
	if err != nil {
		return nil, false, err
	}
	end, err := instant(r.until)
	if err != nil {
		return nil, false, err
	}
	through, err := instant(r.through)
	if err != nil {
		return nil, false, err
	}
	i := intent{from, end, through, r.record, r.sha256}
	if !i.valid() || i.Through.After(e.At) {
		return nil, false, errors.New("need record digest and a nonempty verified prefix within the requested interval")
	}
	for idx := range l.Operations {
		op := &l.Operations[idx]
		if op.Intent.From == i.From {
			if op.Intent != i {
				return nil, false, errors.New("interval already reserved with different evidence")
			}
			return op, false, nil
		}
	}
	if last := l.last(); last != nil && last.Phase != delivered {
		return nil, false, errors.New("reconcile the pending operation first")
	}
	if i.From != l.Cursor {
		return nil, false, errors.New("interval would skip or overlap coverage")
	}
	if e.store.Repository().Head.String() != e.Commit {
		return nil, false, errors.New("start from the verified shared base in an isolated writer")
	}
	status, err := e.store.Status(ctx)
	if err != nil {
		return nil, false, err
	}
	if status.Accepted.Commit == nil || *status.Accepted.Commit != e.Commit || len(status.Staged)+len(status.Unstaged) != 0 {
		return nil, false, errors.New("reserve work only in a clean, isolated writer at the verified base")
	}
	op := operation{Key: l.operationKey(i), Owner: fingerprint(e.binding), Intent: i, Phase: planned, Base: e.observation}
	if op.matches(e.export) {
		return nil, false, errors.New("record already present, reconcile existing work")
	}
	l.Operations = append(l.Operations, op)
	return l.last(), true, nil
}

func (l *ledger) review(r request, e *evidence) error {
	from, err := instant(r.from)
	if err != nil {
		return err
	}
	until, err := instant(r.until)
	if err != nil {
		return err
	}
	if !until.After(from) || from.Before(l.Start) || until.After(l.Cursor) {
		return errors.New("period exceeds demonstrated coverage")
	}
	// A later consolidation may extend the same record. Inspect the latest
	// delivered version of every record on which this period depends.
	needed := make(map[string]*operation)
	for idx := range l.Operations {
		op := &l.Operations[idx]
		if op.Phase != delivered {
			continue
		}
		name := op.Intent.Record
		if needed[name] != nil || (op.Intent.From.Before(until) && op.Intent.Through.After(from)) {
			needed[name] = op
		}
	}
	for _, op := range needed {
		if !op.matches(e.export) {
			return errors.New("published evidence changed, revalidate the period")
		}
	}
	return nil
}

// sendFunc provides a fault seam for tests. The command only uses the local
// create-only destination. A failed call can have taken effect.
type sendFunc func(string, delivery) error

func execute(ctx context.Context, r request, now func() time.Time, send sendFunc) (*response, error) {
	host, err := privateHost(r.host)
	if err != nil {
		return nil, err
	}
	r.host = host
	name := filepath.Join(host, stateFile)
	var l ledger
	if r.action == "status" {
		if err := loadFile(name, &l); err != nil {
			return nil, err
		}
		if err := l.check(host); err != nil {
			return nil, err
		}
		return &response{"status", fingerprint(l.Grant), l.Grant, l.AuthorizedAt, &l.Cursor, l.last()}, nil
	}
	e, err := verify(ctx, r, now())
	if err != nil {
		return nil, err
	}
	out := &response{Outcome: "inspected", Binding: fingerprint(e.binding), Grant: e.binding, Verified: e.observation}
	if r.action == "inspect" {
		if err := e.recheck(ctx, r); err != nil {
			return nil, err
		}
		return out, nil
	}
	first := r.action == "init"
	if first || r.action == "authorize" {
		if r.approve != out.Binding {
			return nil, errors.New("exact reviewed binding required")
		}
	}
	if first {
		start, err := instant(r.from)
		if err != nil || start.After(e.At) {
			return nil, errors.New("confirm the first authorized interval start")
		}
		if err := e.recheck(ctx, r); err != nil {
			return nil, err
		}
		l = ledger{Grant: e.binding, Start: start, Cursor: start}
	}
	lock, err := lockHost(ctx, host, first)
	if err != nil {
		return nil, err
	}
	defer lock.Release()
	if !fresh(e.At, now()) {
		return nil, errors.New("verification expired, observe again")
	}
	if !first {
		if err := loadFile(name, &l); err != nil {
			return nil, fmt.Errorf("cannot resume, reconcile first: %w", err)
		}
		if err := l.check(host); err != nil {
			return nil, err
		}
	}
	if e.At.Before(l.AuthorizedAt.At) {
		return nil, errors.New("observation predates authorization")
	}
	op := l.last()
	if op != nil && (e.At.Before(op.Base.At) || (op.Publication != nil && e.At.Before(op.Publication.At))) {
		return nil, errors.New("observation predates operation evidence")
	}
	if r.action == "authorize" {
		if r.replaces != fingerprint(l.Grant) || e.target != l.Grant.target || e.Stream != l.Grant.Stream {
			return nil, errors.New("handoff requires the existing grant and same stream and destination")
		}
		if op != nil && op.Phase != delivered {
			return nil, errors.New("reconcile pending receipts before changing ownership")
		}
	} else if e.binding != l.Grant {
		return nil, errors.New("wrong owner, destination or routine tree, require a new authorization decision")
	}
	if err := e.recheck(ctx, r); err != nil {
		return nil, err
	}
	if !fresh(e.At, now()) {
		return nil, errors.New("verification expired, observe again")
	}
	if r.action == "published" || r.action == "deliver" || r.action == "reconcile" {
		if !r.confirmed || r.localTip != e.store.Repository().Head.String() {
			return nil, errors.New("refresh after verifying publication of the current local tip")
		}
	}
	out.Cursor, out.Operation = &l.Cursor, op
	switch r.action {
	case "init", "authorize":
		if err := e.establish(r.machine); err != nil {
			return nil, err
		}
		l.Grant, l.AuthorizedAt, l.StateKey = e.binding, e.observation, e.stateKey()
		out.Grant, out.Binding = e.binding, fingerprint(e.binding)
		out.Outcome = "authorized"
	case "review":
		if err := l.review(r, e); err != nil {
			return nil, err
		}
		out.Outcome = "ready"
		return out, nil
	case "begin":
		op, created, err := l.begin(ctx, r, e)
		if err != nil {
			return nil, err
		}
		out.Operation = op
		if !created {
			out.Outcome = "existing"
			return out, nil
		}
		out.Outcome = "reserved"
	case "accepted", "published", "deliver", "reconcile":
		if op == nil || r.key != op.Key {
			return nil, errors.New("need the active operation key")
		}
		if op.Phase == delivered {
			out.Outcome = "existing"
			return out, nil
		}
		switch r.action {
		case "accepted":
			if op.Phase != planned {
				return nil, errors.New("acceptance already recorded")
			}
			local, err := e.accepted(ctx, op)
			if err != nil {
				return nil, err
			}
			op.Local, op.Phase = local, accepted
		case "published":
			if op.Phase != accepted || e.Commit == op.Base.Commit || !op.matches(e.export) {
				return nil, errors.New("need local acceptance and the exact output in a verified shared revision")
			}
			op.Publication, op.Phase = &publication{e.observation, r.localTip}, published
		case "deliver", "reconcile":
			if err := l.finish(ctx, r, e, now, send); err != nil {
				return nil, err
			}
		}
		out.Outcome = op.Phase
	default:
		return nil, errors.New("unknown action")
	}
	if err := saveFile(name, l, first); err != nil {
		return nil, err
	}
	return out, nil
}

// finish durably records uncertainty before contacting the simulated
// destination. Only positive confirmation can advance the cursor.
func (l *ledger) finish(ctx context.Context, r request, e *evidence, now func() time.Time, send sendFunc) error {
	op := l.last()
	host := r.host
	name := filepath.Join(host, stateFile)

	if !op.matches(e.export) {
		return errors.New("shared output changed, suspend effects")
	}
	if op.Phase == published && r.action == "deliver" {
		op.Phase = sending
		if err := saveFile(name, l, false); err != nil {
			return err
		}
		if err := e.recheck(ctx, r); err != nil {
			return err
		}
		if !fresh(e.At, now()) {
			return errors.New("verification expired, reconcile before delivery")
		}
		if send == nil {
			send = func(name string, d delivery) error { return saveFile(name, d, true) }
		}
		if err := send(receiptPath(host, op.Key), op.receipt()); err != nil {
			return fmt.Errorf("delivery uncertain, reconcile without resending: %w", err)
		}
	}
	if op.Phase != sending {
		return errors.New("no verified publication or uncertain delivery to reconcile")
	}
	if err := op.confirm(host); err != nil {
		return err
	}
	d := op.receipt()
	op.Delivery, op.Phase, l.Cursor = &d, delivered, op.Intent.Through
	return nil
}
