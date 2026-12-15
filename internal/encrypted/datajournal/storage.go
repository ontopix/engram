//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package datajournal

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"math"

	"github.com/ontopix/engram/internal/encrypted/wire"
)

const (
	version    = "data-journal/e6-1/" + wire.Profile
	maxBytes   = 2 << 20
	maxHistory = 64
)

// Seal commits to the entire versioned image, including the pin, completed
// attempts, clock floor, possible transfers and unresolved obligations.
type Seal struct {
	Generation uint64
	Digest     [32]byte
}

// Anchor is a separately protected monotonic slot for this binding. Only a
// provisioned, never-used slot may return zero. Loss or suspected restoration
// is an error. Read it independently of the store on every open and write.
type Anchor interface {
	Load(context.Context) (Seal, error)
}

// Store is the controller's recoverable CAS over the private bytes AND their
// external seal. CompareAndSwap must durably check old and install both or
// neither, serialize all writers, and reject an inconsistent preimage. Lost
// acknowledgments are errors. Load returns a bounded private copy (nil only
// before creation). An unfinished transaction must recover or block reads.
// The lab supplies only a test model of this host capability.
type Store interface {
	Load(context.Context) ([]byte, error)
	CompareAndSwap(ctx context.Context, old, next Seal, image []byte) error
}

type snapshot State
type image struct {
	Version string
	Pin     Pin
	State   snapshot
}

type transaction struct {
	Journal
	ctx   context.Context
	seal  Seal
	state State
}

func (j Journal) open(ctx context.Context) (*transaction, error) {
	if ctx == nil || j.Anchor == nil || j.Store == nil || j.Host == nil {
		return nil, ErrCapability
	}
	if !j.Pin.valid() {
		return nil, ErrInvalid
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	seal, err := j.Anchor.Load(ctx)
	if err != nil {
		return nil, ErrStorage
	}
	raw, err := j.Store.Load(ctx)
	if err != nil || len(raw) > maxBytes {
		return nil, ErrStorage
	}
	t := &transaction{Journal: j, ctx: ctx, seal: seal}
	if seal == (Seal{}) && raw == nil {
		return t, nil
	}
	if seal.Generation == 0 || sha256.Sum256(raw) != seal.Digest {
		return nil, ErrStorage
	}
	var im image
	if json.Unmarshal(raw, &im) != nil || im.Version != version || im.Pin != j.Pin ||
		im.State.Generation != seal.Generation || im.State.TimeFloor <= 0 ||
		len(im.State.Attempts) > maxHistory {
		return nil, ErrStorage
	}
	canonical, err := json.Marshal(im)
	if err != nil || !bytes.Equal(raw, canonical) {
		return nil, ErrStorage
	}
	t.state = State(im.State)
	return t, ctx.Err()
}

// commit verifies the exact protected image after CAS, including the anchor.
// Never infer failure to commit from a lost acknowledgement.
func (t *transaction) commit() error {
	if t.ctx.Err() != nil {
		return t.ctx.Err()
	}
	if t.seal.Generation == math.MaxUint64 {
		return ErrLimit
	}
	t.state.Generation++
	raw, err := json.Marshal(image{version, t.Pin, snapshot(t.state)})
	if err != nil || len(raw) > maxBytes {
		return ErrLimit
	}
	next := Seal{t.state.Generation, sha256.Sum256(raw)}
	if t.Store.CompareAndSwap(t.ctx, t.seal, next, bytes.Clone(raw)) != nil {
		return ErrStorage
	}
	stored, err := t.Store.Load(t.ctx)
	if err != nil || !bytes.Equal(raw, stored) {
		return ErrStorage
	}
	seal, err := t.Anchor.Load(t.ctx)
	if err != nil || seal != next {
		return ErrStorage
	}
	t.seal = next
	return t.ctx.Err()
}

// Preserve time even on a failed check. Call before mutating attempt fields.
func (t *transaction) clock() error {
	if t.ctx.Err() != nil {
		return t.ctx.Err()
	}
	now, err := t.Host.Now(t.ctx)
	if err != nil || now <= 0 || now < t.state.TimeFloor {
		return ErrTime
	}
	if now > t.state.TimeFloor {
		t.state.TimeFloor = now
		return t.commit()
	}
	return t.ctx.Err()
}

// Create is local provisioning only. A matching remote cannot recreate a slot.
func (j Journal) Create(ctx context.Context) (State, error) {
	t, err := j.open(ctx)
	if err != nil {
		return State{}, err
	}
	if t.seal.Generation != 0 {
		return State{}, ErrChanged
	}
	if err := t.clock(); err != nil {
		return State{}, err
	}
	return t.state, nil
}

// Read reports historical evidence only, even without a current clock.
func (j Journal) Read(ctx context.Context) (State, error) {
	t, err := j.open(ctx)
	if err != nil {
		return State{}, err
	}
	if t.seal.Generation == 0 {
		return State{}, ErrStorage
	}
	return t.state, nil
}

// run uses a caller-pinned generation. A clock advance or an ambiguous write
// can change the generation even on error. Reopen before any further action.
func (j Journal) run(ctx context.Context, generation uint64, apply func(*transaction) error) (State, error) {
	t, err := j.open(ctx)
	if err != nil {
		return State{}, err
	}
	if generation == 0 || generation != t.seal.Generation {
		return State{}, ErrChanged
	}
	if err := t.clock(); err != nil {
		return State{}, err
	}
	if err := apply(t); err != nil {
		return State{}, err
	}
	if ctx.Err() != nil {
		return State{}, ctx.Err()
	}
	return t.state, nil
}
