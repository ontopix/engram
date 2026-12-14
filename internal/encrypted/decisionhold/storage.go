//go:build darwin && arm64 && !ios

package decisionhold

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"math"

	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

const (
	version   = "decision-hold/e7-1/" + wire.Profile
	maxBytes  = 1 << 20
	maxClosed = 64
)

type snapshot State
type image struct {
	Version string
	Pin     datajournal.Pin
	State   snapshot
}

type transaction struct {
	j     Journal
	seal  clonejournal.Seal
	state State
	data  datajournal.State
	local Local
}

func (j Journal) ready(ctx context.Context) error {
	if ctx == nil || j.Anchor == nil || j.Images == nil {
		return ErrCapability
	}
	if !validPin(j.Data.Pin) {
		return ErrInvalid
	}
	return ctx.Err()
}

// Create is for explicit virgin provisioning with an initialized E6 journal.
// A lost or restored slot must return an error even if no files remain.
func (j Journal) Create(ctx context.Context) (State, error) {
	if err := j.ready(ctx); err != nil {
		return State{}, err
	}
	old, err := j.Anchor.Load(ctx)
	if err != nil || old != (clonejournal.Seal{}) {
		return State{}, ErrStorage
	}
	data, err := j.Data.Read(ctx)
	if err != nil || data.Last().Pending() {
		return State{}, ErrBlocked
	}
	t := transaction{j: j, data: data}
	return t.commit(ctx)
}

// Read reports only historical evidence. Reopen after every error including
// a missing acknowledgment. Never infer absence from an unsuccessful read.
func (j Journal) Read(ctx context.Context) (State, error) {
	t, err := j.load(ctx)
	if err != nil {
		return State{}, err
	}
	return t.state, nil
}

func (j Journal) load(ctx context.Context) (*transaction, error) {
	if err := j.ready(ctx); err != nil {
		return nil, err
	}
	seal, err := j.Anchor.Load(ctx)
	if err != nil || seal.Generation == 0 {
		return nil, ErrStorage
	}
	raw, err := j.Images.Get(ctx, seal)
	if err != nil || len(raw) == 0 || len(raw) > maxBytes || sha256.Sum256(raw) != seal.Digest {
		return nil, ErrStorage
	}
	var im image
	if json.Unmarshal(raw, &im) != nil || im.Version != version || im.Pin != j.Data.Pin ||
		im.State.Generation != seal.Generation || im.State.DataGeneration == 0 ||
		len(im.State.Closed) > maxClosed || !im.State.Hold.valid(im.Pin) {
		return nil, ErrStorage
	}
	canonical, err := json.Marshal(im)
	if err != nil || !bytes.Equal(raw, canonical) {
		return nil, ErrStorage
	}
	if again, err := j.Anchor.Load(ctx); err != nil || again != seal || ctx.Err() != nil {
		return nil, ErrStorage
	}
	return &transaction{j: j, seal: seal, state: State(im.State)}, nil
}

func (j Journal) inspect(ctx context.Context) (*transaction, error) {
	t, err := j.load(ctx)
	if err != nil {
		return nil, err
	}
	if j.Inspect == nil {
		return nil, ErrCapability
	}
	t.local, err = j.Inspect(ctx, j.Data.Pin)
	if err != nil || !t.local.valid(j.Data.Pin) {
		return nil, ErrBlocked
	}
	t.data, err = j.Data.Read(ctx)
	if err != nil || t.data.Generation < t.state.DataGeneration {
		return nil, ErrStorage
	}
	if err := t.current(ctx); err != nil {
		return nil, err
	}
	return t, nil
}

func (j Journal) begin(ctx context.Context, generation uint64) (*transaction, error) {
	if generation == 0 {
		return nil, ErrChanged
	}
	t, err := j.inspect(ctx)
	if err != nil {
		return nil, err
	}
	if t.seal.Generation != generation {
		return nil, ErrChanged
	}
	return t, nil
}

// Recheck the selected preimage after blocking host callbacks and private
// staging. Competing, complete but unselected images have no authority.
func (t *transaction) current(ctx context.Context) error {
	if t.seal.Generation != 0 {
		raw, err := t.j.Images.Get(ctx, t.seal)
		if err != nil || len(raw) > maxBytes || sha256.Sum256(raw) != t.seal.Digest {
			return ErrStorage
		}
	}
	got, err := t.j.Anchor.Load(ctx)
	if err != nil || ctx.Err() != nil {
		return ErrStorage
	}
	if got != t.seal {
		return ErrChanged
	}
	return nil
}

func (t *transaction) commit(ctx context.Context) (State, error) {
	if _, err := t.save(ctx); err != nil {
		return State{}, err
	}
	return t.state, nil
}

func (t *transaction) save(ctx context.Context) (clonejournal.Seal, error) {
	var zero clonejournal.Seal
	if t.seal.Generation == math.MaxUint64 || len(t.state.Closed) > maxClosed {
		return zero, ErrLimit
	}
	t.state.Generation = t.seal.Generation + 1
	t.state.DataGeneration = t.data.Generation
	raw, err := json.Marshal(image{version, t.j.Data.Pin, snapshot(t.state)})
	if err != nil || len(raw) > maxBytes {
		return zero, ErrLimit
	}
	next := clonejournal.Seal{Generation: t.state.Generation, Digest: sha256.Sum256(raw)}
	if ctx.Err() != nil || t.j.Images.Put(ctx, next, bytes.Clone(raw)) != nil {
		return zero, ErrStorage
	}
	check, err := t.j.Images.Get(ctx, next)
	if err != nil || !bytes.Equal(raw, check) {
		return zero, ErrStorage
	}
	// The operation lock covers both journals. Check the exact E6 floor
	// again even when a review or a storage callback took a long time.
	if data, err := t.j.Data.Read(ctx); err != nil || data.Generation != t.data.Generation {
		return zero, ErrChanged
	}
	if err := t.current(ctx); err != nil {
		return zero, err
	}
	if t.j.Anchor.CompareAndSwap(ctx, t.seal, next) != nil {
		return zero, ErrStorage
	}
	got, err := t.j.load(ctx)
	if err != nil || got.seal != next {
		return zero, ErrStorage
	}
	return next, nil
}
