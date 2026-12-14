//go:build darwin && arm64 && !ios && ed25519lab

// Package sharedview implements private shared reads in the synthetic
// draft.2 laboratory. Only Refresh takes a transport capability. The host
// serializes operations across the binding, including other controllers,
// and protects its clock, identity, approvals and journal outside Git.
// No result authorizes publication, reconciliation or a later operation.
//
// Bind a new Receive closure only for explicit refresh. Retain the
// successful Received tuple privately for Offline. Authorize must check
// Observe before and after acquisition, Read for releasing a view or
// copying its contents, Inspect for Status and Export for a separate
// filesystem release. A private result already delivered is plaintext
// under the recipient's custody.
package sharedview

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

var (
	ErrDenied  = errors.New("shared read: private permission unavailable")
	ErrState   = errors.New("shared read: protected state unavailable or changed")
	ErrTime    = errors.New("shared read: unreliable clock or expired authority")
	ErrPending = errors.New("shared read: pending authorization")
	ErrBlocked = errors.New("shared read: unresolved restriction")
	ErrRefresh = errors.New("shared read: refresh incomplete")
	ErrData    = errors.New("shared read: authenticated snapshot unavailable")
	ErrExport  = errors.New("shared read: private export unavailable")
	ErrCleanup = errors.New("shared read: inspect private staging")
)

type Action string

const (
	Inspect Action = "status"
	Read    Action = "offline"
	Observe Action = "refresh"
	Export  Action = "export"
)

// Request is a private local permission check. Export alone names a target.
// DestinationID includes the identity of its pre-existing private parent.
type Request struct {
	Action                     Action
	Pin                        clonejournal.Pin
	Generation                 uint64
	Observed                   clonejournal.Observation
	Destination, DestinationID string
}

// Approval grants only the exact requested action until Expires (Unix
// seconds). LocalTip is optional, from independent read-only inspection of
// the pinned local branch. Leave it zero if unavailable.
type Approval struct {
	Expires  int64
	LocalTip gitraw.OID
}

// Authorize is mandatory, local, synchronous and repeatable. Verify the
// protected identity and binding, explicit purpose, checkout, host holds,
// recovery state and exact export destination. Reject any need for an
// independent comparison. This experiment provides continuity only.
type Authorize func(context.Context, Request) (Approval, error)

// Received is the direct conversion of a private cloneflow.Result. The
// trusted host retains this exact tuple for offline use. A cache entry,
// repository, or independently assembled set of fields cannot attest it.
type Received struct {
	Checkpoint evidence.Checkpoint
	Data       *bundle.Verified
	Digest     string
	Expires    int64
}

// Receive binds Reader.Receive to the authorized material and nil
// confirmation in the composition root. Keep the provider and all key
// material there. Use the supplied journal, generation and context once.
type Receive func(context.Context, clonejournal.Journal, uint64) (clonejournal.State, Received, error)

type Controller struct {
	journal   clonejournal.Journal
	authorize Authorize
}

// New borrows the independently provisioned invited journal. Its trusted
// clock must retain the high-water mark across restarts. In addition to
// the durable journal floor, reject regression within this controller,
// even after a failed check or a read-only operation.
func New(j clonejournal.Journal, authorize Authorize) *Controller {
	c := &Controller{journal: j, authorize: authorize}
	if j.Now != nil {
		var peak atomic.Int64
		c.journal.Now = func(ctx context.Context) (int64, error) {
			n, err := j.Now(ctx)
			if err != nil || n <= 0 {
				return 0, ErrTime
			}
			for {
				previous := peak.Load()
				if n < previous {
					return 0, ErrTime
				}
				if peak.CompareAndSwap(previous, n) {
					return n, nil
				}
			}
		}
	}
	return c
}

func (c *Controller) load(ctx context.Context) (clonejournal.State, error) {
	if c == nil || c.authorize == nil || ctx == nil || c.journal.Pin.Creation {
		return clonejournal.State{}, ErrDenied
	}
	s, err := c.journal.Read(ctx)
	if err != nil || s.Generation == 0 || s.TimeFloor <= 0 {
		return clonejournal.State{}, ErrState
	}
	return s, nil
}

// A failed scan requires another explicit observation. A signed hold,
// interrupted installation or fork requires separate reconciliation.
func restriction(s clonejournal.State, at int64, refresh bool) error {
	switch {
	case s.Receiving || s.Conflict.Kind != "" || s.Installation.Attempt != "" && s.Installation.CompletedAt == 0:
		return ErrBlocked
	case s.Pending != (clonejournal.PendingAudit{}) || len(s.Holds) > 0 && s.Holds[len(s.Holds)-1].Kind == wire.Authorize:
		return ErrPending
	case len(s.Holds) > 0:
		return ErrBlocked
	case s.Observed.At != 0 && at >= s.Observed.PolicyExpires:
		return ErrTime
	case !refresh && (s.RefreshRequired || s.Observed.At == 0):
		return ErrRefresh
	}
	return nil
}

type destination struct{ path, id string }

// check closes the gap after blocking local work. Generation covers the
// whole anchored state, including obligations invisible in the Git tips.
func (c *Controller) check(ctx context.Context, s clonejournal.State, action Action, target destination) (Approval, int64, error) {
	if ctx.Err() != nil {
		return Approval{}, 0, ErrState
	}
	req := Request{Action: action, Pin: c.journal.Pin, Generation: s.Generation, Observed: s.Observed,
		Destination: target.path, DestinationID: target.id}
	approval, err := c.authorize(ctx, req)
	if err != nil {
		return Approval{}, 0, ErrDenied
	}
	current, err := c.load(ctx)
	if err != nil || current.Generation != s.Generation || current.Observed != s.Observed {
		return Approval{}, 0, ErrState
	}
	now, err := c.journal.Now(ctx)
	if err != nil || now < current.TimeFloor || now >= approval.Expires {
		return Approval{}, 0, ErrTime
	}
	if action != Inspect {
		if err := restriction(current, now, action == Observe); err != nil {
			return Approval{}, 0, err
		}
	}
	if ctx.Err() != nil || approval.LocalTip.Valid() && string(approval.LocalTip.Format()) != c.journal.Pin.Inner {
		return Approval{}, 0, ErrState
	}
	return approval, now, nil
}

// Offline answers only for the last protected historical observation.
// This method has no way to acquire missing objects or advance the floor.
func (c *Controller) Offline(ctx context.Context, prior Received) (View, error) {
	s, err := c.load(ctx)
	if err != nil {
		return View{}, err
	}
	return c.view(ctx, s, prior, false)
}

// Refresh requires a new durable read even at equality. Never substitute
// an older observation or infer integration from a successful receive.
func (c *Controller) Refresh(ctx context.Context, receive Receive) (View, error) {
	if receive == nil {
		return View{}, ErrDenied
	}
	before, err := c.load(ctx)
	if err != nil {
		return View{}, err
	}
	approval, started, err := c.check(ctx, before, Observe, destination{})
	if err != nil {
		return View{}, err
	}
	next, data, err := receive(ctx, c.journal, before.Generation)
	if err != nil {
		switch {
		case errors.Is(err, clonejournal.ErrPending):
			return View{}, ErrPending
		case errors.Is(err, clonejournal.ErrTime):
			return View{}, ErrTime
		default:
			return View{}, ErrRefresh
		}
	}
	after, err := c.load(ctx)
	if err != nil || after.Generation <= before.Generation || next.Generation != after.Generation ||
		next.Observed != after.Observed || after.Installation != before.Installation ||
		after.Observed.At < started || after.Observed.At != after.TimeFloor || after.RefreshRequired {
		return View{}, ErrState
	}
	// The receipt remains historical evidence even if the local grant
	// expired or was withdrawn during the receive. Release no view then.
	_, now, err := c.check(ctx, after, Observe, destination{})
	if err != nil {
		return View{}, err
	}
	if now >= approval.Expires {
		return View{}, ErrTime
	}
	return c.view(ctx, after, data, true)
}

func (Controller) MarshalJSON() ([]byte, error) { return nil, ErrDenied }
func (Controller) Format(f fmt.State, _ rune)   { fmt.Fprint(f, "[private controller]") }
func (Request) MarshalJSON() ([]byte, error)    { return nil, ErrDenied }
func (Request) Format(f fmt.State, _ rune)      { fmt.Fprint(f, "[private request]") }
func (Approval) MarshalJSON() ([]byte, error)   { return nil, ErrDenied }
func (Approval) Format(f fmt.State, _ rune)     { fmt.Fprint(f, "[private approval]") }
func (Received) MarshalJSON() ([]byte, error)   { return nil, ErrDenied }
func (Received) Format(f fmt.State, _ rune)     { fmt.Fprint(f, "[private observation]") }
