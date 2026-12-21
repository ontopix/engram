//go:build darwin && arm64 && !ios

package receipts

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
	version    = "private-receipts/e5-1/" + wire.Profile
	maxBytes   = 1 << 20
	maxEntries = 64
)

type mode int

const (
	existing mode = iota
	create
	bind
)

// Pin commits to the complete local mandate, including still-open holds.
// Neither recording nor redelivering a receipt removes an obligation.
type entry struct {
	Channel, ID             string
	Pin                     [32]byte
	ReservedAt, CompletedAt int64
	Nonce                   string
	Digest                  [32]byte
	Request, Reply          []byte
}

type image struct {
	Version, Directory, Controller string
	Local                          evidence.Peer
	Generation                     uint64
	Previous                       [32]byte
	TimeFloor                      int64
	Entries                        []entry
}

func (im *image) valid() bool {
	if im.TimeFloor <= 0 || len(im.Entries) == 0 || len(im.Entries) > maxEntries {
		return false
	}
	ids, channels, nonces := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, e := range im.Entries {
		if !token(e.ID, 32) || !token(e.Channel, 32) || e.Pin == [32]byte{} || ids[e.ID] || channels[e.Channel] {
			return false
		}
		ids[e.ID], channels[e.Channel] = true, true
		if e.Request == nil {
			if e.Nonce != "" || e.Digest != [32]byte{} || e.ReservedAt != 0 || e.CompletedAt != 0 || e.Reply != nil {
				return false
			}
			continue
		}
		if !packet(e.Request) || !token(e.Nonce, 64) || nonces[e.Nonce] ||
			e.Digest != sha256.Sum256(e.Request) || e.ReservedAt <= 0 || e.ReservedAt > im.TimeFloor {
			return false
		}
		nonces[e.Nonce] = true
		if e.Reply == nil {
			if e.CompletedAt != 0 {
				return false
			}
		} else if !packet(e.Reply) || e.CompletedAt < e.ReservedAt || e.CompletedAt > im.TimeFloor {
			return false
		}
	}
	return true
}

func (im *image) selectPin(p Pin, m mode) (*entry, error) {
	if im.Controller != p.Controller || im.Local != p.Local {
		return nil, ErrTrust
	}
	pin := p.commitment()
	for i := range im.Entries {
		e := &im.Entries[i]
		if e.ID == p.Plan.ID || e.Channel == p.Plan.Subject.Channel {
			if m != existing || e.Pin != pin || e.ID != p.Plan.ID || e.Channel != p.Plan.Subject.Channel {
				return nil, ErrConflict
			}
			return e, nil
		}
	}
	if m == existing {
		return nil, ErrTrust
	}
	if len(im.Entries) >= maxEntries {
		return nil, ErrLimit
	}
	im.Entries = append(im.Entries, entry{ID: p.Plan.ID, Channel: p.Plan.Subject.Channel, Pin: pin})
	return &im.Entries[len(im.Entries)-1], nil
}

type transaction struct {
	*directory
	ctx     context.Context
	j       Journal
	seal    clonejournal.Seal
	raw     []byte
	image   image
	pending bool
}

type change func(context.Context, *entry, int64) (bool, error)

func (j Journal) run(ctx context.Context, m mode, apply change) error {
	if ctx == nil {
		return ErrTrust
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	d, err := lock(ctx, j.Dir)
	if err != nil {
		return err
	}
	defer d.close()
	if err = j.authenticate(ctx); err != nil {
		return err
	}
	t := transaction{directory: d, ctx: ctx, j: j}
	if err = t.restore(m == create); err != nil {
		return err
	}
	e, err := t.image.selectPin(j.Pin, m)
	if err != nil {
		return err
	}
	if t.pending {
		// Only the exact already accepted image may finish publication,
		// and only after checking the caller's independent pin.
		if err = t.publish(); err != nil {
			return err
		}
	}
	if err = t.observe(m != existing); err != nil {
		return err
	}
	if apply != nil {
		// Work on a copy. A second clock sample after signature checks can
		// be durably advanced without accidentally committing a failed edit.
		next := *e
		write, editErr := apply(ctx, &next, t.image.TimeFloor)
		if editErr != nil {
			return editErr
		}
		if write {
			// Signature checks may take time. Recheck the independent
			// mandate and its obligations at the actual persistence gate.
			if err = j.authenticate(ctx); err != nil {
				return err
			}
			if err = t.observe(false); err != nil {
				return err
			}
			if (e.Request == nil || j.Pin.Local == j.Pin.Plan.Audience) && t.image.TimeFloor >= j.Pin.Plan.Expires {
				return ErrTime
			}
			*e = next
			if !t.image.valid() { // includes controller-wide nonce conflicts
				return ErrConflict
			}
			return t.commit()
		}
	}
	return t.confirm()
}

func (t *transaction) observe(force bool) error {
	now, err := t.j.Host.Now(t.ctx)
	if err != nil || now <= 0 || now < t.image.TimeFloor {
		return ErrTime
	}
	if force || now > t.image.TimeFloor {
		t.image.TimeFloor = now
		return t.commit()
	}
	return nil
}

func (t *transaction) restore(creating bool) error {
	seal, err := t.j.Anchor.Load(t.ctx)
	if err != nil {
		return ErrState
	}
	raw, next, err := t.files()
	if err != nil {
		return err
	}
	if creating {
		if raw != nil || next != nil || seal != (clonejournal.Seal{}) {
			return ErrState
		}
		t.image = image{Version: version, Directory: t.identity, Controller: t.j.Pin.Controller, Local: t.j.Pin.Local}
		return nil
	}
	if next != nil {
		raw = next
	}
	if seal.Generation == 0 || raw == nil || sha256.Sum256(raw) != seal.Digest {
		return ErrState
	}
	im := &t.image
	if json.Unmarshal(raw, im) != nil || im.Version != version || im.Directory != t.identity ||
		im.Controller != t.j.Pin.Controller || im.Local != t.j.Pin.Local ||
		im.Generation != seal.Generation || !im.valid() {
		return ErrState
	}
	canonical, err := json.Marshal(im)
	if err != nil || !bytes.Equal(raw, canonical) {
		return ErrState
	}
	t.seal, t.raw, t.pending = seal, raw, next != nil
	return nil
}

// Recheck after host callbacks. No stale handle is allowed to recreate lost
// state or overwrite a conflicting generation.
func (t *transaction) confirm() error {
	got, err := t.j.Anchor.Load(t.ctx)
	if err != nil || got != t.seal {
		return ErrState
	}
	raw, next, err := t.files()
	if err != nil {
		return err
	}
	if !bytes.Equal(raw, t.raw) || next != nil {
		return ErrState
	}
	if t.ctx.Err() != nil {
		return ErrCanceled
	}
	return nil
}

func (t *transaction) commit() error {
	if t.seal.Generation == math.MaxUint64 {
		return ErrLimit
	}
	t.image.Generation = t.seal.Generation + 1
	t.image.Previous = t.seal.Digest
	raw, err := json.Marshal(t.image)
	if err != nil || len(raw) > maxBytes {
		return ErrLimit
	}
	if err = t.confirm(); err != nil {
		return err
	}
	if err = t.stage(raw); err != nil {
		return err
	}
	before, staged, err := t.files()
	if err != nil || !bytes.Equal(before, t.raw) || !bytes.Equal(staged, raw) {
		return ErrStorage
	}
	next := clonejournal.Seal{Generation: t.image.Generation, Digest: sha256.Sum256(raw)}
	if t.ctx.Err() != nil || t.j.Anchor.CompareAndSwap(t.ctx, t.seal, next) != nil {
		return ErrState
	}
	t.seal, t.raw = next, raw
	return t.publish()
}

func (t *transaction) publish() error {
	got, err := t.j.Anchor.Load(t.ctx)
	if err != nil || got != t.seal || t.ctx.Err() != nil {
		return ErrState
	}
	before, next, err := t.files()
	if err != nil || !bytes.Equal(next, t.raw) ||
		(t.seal.Generation == 1 && before != nil) ||
		(t.seal.Generation > 1 && (before == nil || sha256.Sum256(before) != t.image.Previous)) {
		return ErrState
	}
	if t.root.Rename(stageName, stateName) != nil || flush(t.dir) != nil {
		return ErrStorage
	}
	return t.confirm()
}
