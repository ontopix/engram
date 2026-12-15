//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

// Package install binds a synthetic E4 receiver's last verified range to one
// local checkout. It has no transport, signature provider or grant authority.
package install

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
)

// Error excludes all host diagnostics and private evidence. The bridge
// also preserves checkout, journal and context failure categories.
type Error string

func (e Error) Error() string { return "clone install: " + string(e) }

const (
	ErrCapability Error = "missing capability"
	ErrInvalid    Error = "inconsistent approval"
	ErrRecheck    Error = "revalidation failed"
	ErrUncertain  Error = "installation needs reconciliation"
)

// Approval is the host's immutable private authorization. Set Pin.Checkout
// with checkout.DestinationID(Destination) before creating the journal.
// Pin.Branch is the approved full local ref. Operation is the last data
// header's operation ID. Attempt identifies this local installation.
// Expires is an exclusive Unix seconds deadline.
type Approval struct {
	Pin         clonejournal.Pin
	Observed    clonejournal.Observation
	Destination string
	Attempt     string
	Operation   string
	Range       bundle.Range
	Expires     int64
}

func (Approval) Format(f fmt.State, _ rune)   { fmt.Fprint(f, "[private installation approval]") }
func (Approval) MarshalJSON() ([]byte, error) { return nil, ErrInvalid }

// Recheck must freshly verify the exact remote checkpoint and local grants
// under the journal lock. Return the independently confirmed approval only
// on success. Honor the supplied context and never reenter the journal.
type Recheck func(context.Context) (Approval, error)

func (a Approval) check(ctx context.Context, j clonejournal.Journal, generation uint64, reconcile bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.Pin != j.Pin || a.Pin.Creation || a.Observed.At == 0 ||
		a.Observed.Head.Binding != a.Pin.Binding || !a.Range.Tip.Valid() ||
		a.Observed.Head.Inner != string(a.Range.Format()) || a.Observed.Head.Tip != a.Range.Tip.String() ||
		a.Range.Length <= 0 || a.Range.Length > bundle.SyntheticLimits().PackageBytes ||
		len(a.Operation) != 32 || a.Operation == strings.Repeat("0", 32) ||
		len(a.Attempt) != 32 || a.Expires <= a.Observed.At {
		return ErrInvalid
	}
	if err := a.destination(); err != nil {
		return err
	}
	s, err := j.Read(ctx)
	if err != nil {
		return err
	}
	if s.Generation != generation || s.Observed != a.Observed {
		return clonejournal.ErrChanged
	}
	if (s.Installation.Attempt != "") != reconcile || s.Installation.CompletedAt != 0 {
		return clonejournal.ErrBlocked
	}
	if s.TimeFloor >= a.Expires {
		return clonejournal.ErrTime
	}
	return nil
}

func (a Approval) destination() error {
	id, err := checkout.DestinationID(a.Destination)
	if err != nil {
		return err
	}
	if id != a.Pin.Checkout {
		return ErrInvalid
	}
	return nil
}

func (a Approval) stage(r checkout.Receipt) clonejournal.InstallStage {
	return clonejournal.InstallStage{
		Operation: a.Operation, Base: a.Range.Base.String(), Digest: a.Range.Digest,
		Length: a.Range.Length, Expires: a.Expires, ReceiptName: r.Name, ReceiptDigest: r.Digest,
	}
}

// Install consumes one approved observation. A failure returns zero state.
// Read the journal after any error. Never resubmit a pending installation.
func Install(ctx context.Context, j clonejournal.Journal, generation uint64, received *bundle.Verified, a Approval, recheck Recheck) (out clonejournal.State, err error) {
	if ctx == nil || recheck == nil {
		return out, ErrCapability
	}
	if received == nil || received.Range() != a.Range || received.OperationID() != a.Operation {
		return out, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := a.check(ctx, j, generation, false); err != nil {
		return out, err
	}
	// The journal must never double as a staging directory, including
	// through a case or normalization alias on the local filesystem.
	parent, err := os.Lstat(filepath.Dir(a.Destination))
	if err != nil {
		return out, ErrInvalid
	}
	journal, err := os.Lstat(j.Dir)
	if err != nil || os.SameFile(parent, journal) {
		return out, ErrInvalid
	}
	if _, err := os.Lstat(a.Destination); !os.IsNotExist(err) {
		return out, checkout.ErrChanged
	}
	begun, err := j.BeginInstall(ctx, generation, a.Attempt)
	if err != nil {
		return out, err
	}
	var p *checkout.Prepared
	defer func() {
		if p != nil {
			cleanup, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if p.Abort(cleanup) != nil {
				out, err = clonejournal.State{}, errors.Join(err, checkout.ErrCleanup)
			}
		}
	}()
	var failure error
	var moved bool
	prepare := func(ctx context.Context) (clonejournal.InstallStage, error) {
		p, failure = checkout.Stage(ctx, received, a.Range, a.Destination, a.Pin.Branch)
		if failure != nil {
			return clonejournal.InstallStage{}, failure
		}
		return a.stage(p.Receipt()), nil
	}
	validate := func(ctx context.Context) error {
		fresh, err := recheck(ctx)
		if err != nil || fresh != a {
			failure = ErrRecheck
		}
		return failure
	}
	move := func(ctx context.Context, observed clonejournal.Observation, i clonejournal.Installation) error {
		if observed != a.Observed || i.Attempt != a.Attempt || i.Head != observed.Head || i.Stage != a.stage(p.Receipt()) ||
			received.OperationID() != a.Operation || received.Range() != a.Range {
			failure = ErrInvalid
		} else if failure = a.destination(); failure == nil {
			failure = p.Install(ctx)
			moved = failure == nil || failure == checkout.ErrUncertain
		}
		return failure
	}
	staged, err := j.StageInstall(ctx, begun.Generation, a.Attempt, a.Expires, prepare, validate, move)
	if err == clonejournal.ErrInvalid && failure != nil {
		err = failure
	}
	if err == nil {
		out, err = Reconcile(ctx, j, staged.Generation, a)
	}
	if err != nil && moved {
		err = errors.Join(ErrUncertain, err)
	}
	return out, err
}

// Reconcile records a pending, authorized installation only after a fresh
// local inspection. It cannot stage, move, remove or authorize a checkout.
// Supply the original approval and the latest generation from Journal.Read.
func Reconcile(ctx context.Context, j clonejournal.Journal, generation uint64, a Approval) (clonejournal.State, error) {
	if ctx == nil {
		return clonejournal.State{}, ErrCapability
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := a.check(ctx, j, generation, true); err != nil {
		return clonejournal.State{}, err
	}
	var failure error
	out, err := j.CompleteInstall(ctx, generation, func(ctx context.Context, pin clonejournal.Pin, i clonejournal.Installation) (evidence.Checkpoint, error) {
		r := checkout.Receipt{Name: i.Stage.ReceiptName, Digest: i.Stage.ReceiptDigest}
		if pin != a.Pin || i.Attempt != a.Attempt || i.Head != a.Observed.Head || i.Stage != a.stage(r) ||
			i.AuthorizedAt < i.StartedAt || i.AuthorizedAt >= min(a.Expires, a.Observed.PolicyExpires) {
			failure = ErrInvalid
		} else if failure = a.destination(); failure == nil {
			failure = checkout.VerifyInstalled(ctx, a.Destination, pin.Branch, a.Range, r)
		}
		if failure != nil {
			return evidence.Checkpoint{}, failure
		}
		return i.Head, nil
	})
	if err == clonejournal.ErrInvalid && failure != nil {
		return clonejournal.State{}, failure
	}
	return out, err
}
