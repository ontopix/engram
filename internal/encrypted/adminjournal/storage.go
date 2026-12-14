//go:build darwin && arm64 && !ios

package adminjournal

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"math"
	"time"

	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

const (
	version    = "admin-journal/e5-1/" + wire.Profile
	maxBytes   = 16 << 20
	maxEntries = 1 << 16
)

type snapshot State

type image struct {
	Version string
	Binding evidence.Binding
	Branch  string
	State   snapshot
}

func (j Journal) available(ctx context.Context) bool {
	return ctx != nil && j.Images != nil && j.Anchor != nil && j.Now != nil
}

// Read checks the external seal and independent pin. It cannot authorize
// a transfer, replay a dispatch, lift a pause or authenticate a refresh.
func (j Journal) Read(ctx context.Context) (State, error) {
	if !j.available(ctx) {
		return State{}, ErrCapability
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	seal, raw, err := j.load(ctx, false)
	if err != nil {
		return State{}, err
	}
	s, err := j.decode(raw)
	if err != nil || s.Generation != seal.Generation {
		return State{}, ErrState
	}
	return s, nil
}

func (j Journal) load(ctx context.Context, create bool) (clonejournal.Seal, []byte, error) {
	seal, err := j.Anchor.Load(ctx)
	if err != nil || ctx.Err() != nil {
		return seal, nil, ErrState
	}
	if create {
		if seal != (clonejournal.Seal{}) {
			return seal, nil, ErrChanged
		}
		return seal, nil, nil
	}
	if seal.Generation == 0 {
		return seal, nil, ErrState
	}
	raw, err := j.Images.Get(ctx, seal)
	if err != nil || len(raw) == 0 || len(raw) > maxBytes || sha256.Sum256(raw) != seal.Digest {
		return seal, nil, ErrState
	}
	current, err := j.Anchor.Load(ctx)
	if err != nil || ctx.Err() != nil || current != seal {
		return seal, nil, ErrChanged
	}
	return seal, raw, nil
}

func (j Journal) decode(raw []byte) (State, error) {
	var doc image
	if json.Unmarshal(raw, &doc) != nil || doc.Version != version || doc.Binding != j.Binding ||
		doc.Branch != j.Branch || doc.State.Generation == 0 || doc.State.TimeFloor <= 0 {
		return State{}, ErrState
	}
	// Older lab images could record a premature resume or substitute a
	// closure receipt for a competing child's audit. The seal authenticates
	// those bytes but cannot supply the missing evidence.
	for i := range doc.State.Stops {
		stop := &doc.State.Stops[i]
		n := len(stop.ResumeAttempts)
		if stop.ResumedAt != 0 && (n == 0 || stop.ResumeAttempts[n-1] != stop.Resume ||
			stop.ResumedAt < stop.Resume.Observed || stop.ResumedAt >= stop.Resume.Expires) {
			return State{}, ErrState
		}
	}
	for i := range doc.State.Changes {
		c := &doc.State.Changes[i]
		if c.ClosedAt != 0 && c.AuthorizedAt == 0 && c.Closure.Head != c.Approval.Parent &&
			(!hashes(c.Closure.ChildAudit) || c.Closure.ChildAudit == c.Closure.Receipt) {
			return State{}, ErrState
		}
	}
	return State(doc.State), nil
}

// The anchor CAS is the only commit point. An unreferenced image has no
// authority. Verify the exact bytes on both sides of that boundary. An
// ambiguous CAS result never yields a successful dispatch to the caller.
func (j Journal) save(ctx context.Context, old clonejournal.Seal, s State) (State, error) {
	if old.Generation == math.MaxUint64 {
		return State{}, ErrLimit
	}
	s.Generation = old.Generation + 1
	raw, err := json.Marshal(image{version, j.Binding, j.Branch, snapshot(s)})
	if err != nil || len(raw) > maxBytes {
		return State{}, ErrLimit
	}
	next := clonejournal.Seal{Generation: s.Generation, Digest: sha256.Sum256(raw)}
	if ctx.Err() != nil || j.Images.Put(ctx, next, bytes.Clone(raw)) != nil {
		return State{}, ErrStorage
	}
	check, err := j.Images.Get(ctx, next)
	if err != nil || !bytes.Equal(check, raw) || ctx.Err() != nil {
		return State{}, ErrStorage
	}
	if old.Generation != 0 {
		before, err := j.Images.Get(ctx, old)
		if err != nil || len(before) > maxBytes || sha256.Sum256(before) != old.Digest {
			return State{}, ErrState
		}
	}
	if ctx.Err() != nil || j.Anchor.CompareAndSwap(ctx, old, next) != nil {
		return State{}, ErrStorage
	}
	seal, check, err := j.load(ctx, false)
	if err != nil || seal != next || !bytes.Equal(check, raw) {
		return State{}, ErrStorage
	}
	return j.decode(check)
}

func (j Journal) clock(ctx context.Context, floor int64) (int64, error) {
	now, err := j.Now(ctx)
	if err != nil || now <= 0 || now < floor || ctx.Err() != nil {
		return 0, ErrTime
	}
	return now, nil
}

// transition only changes a private candidate. Re-evaluate the exact same
// input against the clock after verification, and check dispatch deadlines
// once more after storage. Never replay a host callback.
type transition[T any] func(*State, T) error

func change[T any](ctx context.Context, j Journal, generation uint64, input T, verify Verify[T], apply transition[T]) (State, error) {
	if generation == 0 {
		return State{}, ErrChanged
	}
	return update(ctx, j, generation, input, verify, nil, apply)
}

// A transition lifting a hold must keep it through the first CAS. Its
// optional receipt records that this exact generation passed the clock
// check after persistence. Never run the receipt on a restart or CAS error.
func update[T any](ctx context.Context, j Journal, generation uint64, input T, verify Verify[T], receipt func(*State, T), apply transition[T]) (State, error) {
	if !j.available(ctx) || verify == nil {
		return State{}, ErrCapability
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	old, raw, err := j.load(ctx, generation == 0)
	if err != nil {
		return State{}, err
	}
	if old.Generation != generation {
		return State{}, ErrChanged
	}
	prior := func() (State, error) {
		if generation == 0 {
			return State{}, nil
		}
		s, err := j.decode(raw)
		if err != nil || s.Generation != generation {
			return State{}, ErrState
		}
		if s.Conflict.Sequence != 0 {
			return State{}, ErrBlocked
		}
		return s, nil
	}
	s, err := prior()
	if err != nil {
		return State{}, err
	}
	now, err := j.clock(ctx, s.TimeFloor)
	if err != nil {
		return State{}, err
	}
	// A failed check still advances trusted time without admitting any
	// part of the candidate. Reread the generation after every error.
	fail := func(reason error) (State, error) {
		original, err := prior()
		if err != nil {
			return State{}, err
		}
		if generation != 0 && now > original.TimeFloor {
			original.TimeFloor = now
			if _, err = j.save(ctx, old, original); err != nil {
				return State{}, err
			}
		}
		return State{}, reason
	}
	s.TimeFloor = now
	if err = apply(&s, input); err != nil {
		return fail(err)
	}

	// Only validated, bounded inputs reach this private copy boundary.
	// In particular a verifier cannot mutate a roster or spent proof list.
	encoded, err := json.Marshal(input)
	var checked T
	if err != nil || len(encoded) > maxBytes || json.Unmarshal(encoded, &checked) != nil {
		return fail(ErrLimit)
	}
	before, err := prior()
	if err != nil {
		return State{}, err
	}
	before.TimeFloor = now
	verdict := verify(ctx, before, checked)
	end, err := j.clock(ctx, now)
	if err != nil {
		return fail(err)
	}
	now = end
	if verdict != nil {
		return fail(ErrInvalid)
	}
	// Reconstruct from the exact validated bytes, even if the caller
	// changed its own input slices during verification.
	var fixed T
	if json.Unmarshal(encoded, &fixed) != nil {
		return fail(ErrInvalid)
	}
	s, err = prior()
	if err != nil {
		return State{}, err
	}
	s.TimeFloor = now
	if err = apply(&s, fixed); err != nil {
		return fail(err)
	}
	committed, err := j.save(ctx, old, s)
	if err != nil {
		return State{}, err
	}
	end, err = j.clock(ctx, now)
	if err != nil {
		return State{}, err
	}
	if end != now {
		previous, err := prior()
		if err != nil {
			return State{}, err
		}
		previous.TimeFloor = end
		if err = apply(&previous, fixed); err != nil {
			// A gate expired during persistence. Preserve both the already
			// committed disposition and the later clock, never a rewind.
			committed.TimeFloor = end
			if _, saveErr := j.followup(ctx, committed); saveErr != nil {
				return State{}, saveErr
			}
			return State{}, err
		}
	}
	if receipt != nil {
		committed.TimeFloor = end
		receipt(&committed, fixed)
		return j.followup(ctx, committed)
	}
	return committed, nil
}

// The protected slot is strictly monotonic. A competing mutation between
// saves invalidates this follow-up, including a new hold or comparison.
func (j Journal) followup(ctx context.Context, s State) (State, error) {
	seal, err := j.Anchor.Load(ctx)
	if err != nil || seal.Generation != s.Generation {
		return State{}, ErrState
	}
	return j.save(ctx, seal, s)
}
