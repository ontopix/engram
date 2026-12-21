//go:build darwin && arm64 && !ios

// Package journalstore stores private synthetic draft.2 journal images on
// macOS ARM64. The host supplies a distinct, durable external anchor and
// a dedicated physical directory for each journal. See README.md.
package journalstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"reflect"

	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
)

type adminImages struct{ storage }

// Admin opens the image half of an administrative journal. Supply the
// separate clonejournal.Anchor directly to adminjournal.Journal. That
// journal owns the CAS and selects the one authoritative image.
func Admin(dir string) (adminjournal.Images, error) {
	id, err := inspect(dir)
	if err != nil {
		return nil, unavailable
	}
	a := adminImages{storage{dir, id, "admin", adminMax}}
	if err := a.locked(context.Background(), func(d *directory) error {
		_, err := d.scan(seal{})
		return err
	}); err != nil {
		return nil, unavailable
	}
	return a, nil
}

func (s storage) accepts(key seal, raw []byte) bool {
	return valid(key) && len(raw) > 0 && int64(len(raw)) <= s.limit && sha256.Sum256(raw) == key.Digest
}

func (a adminImages) Put(ctx context.Context, key seal, raw []byte) error {
	if !a.accepts(key, raw) {
		return unavailable
	}
	return a.locked(ctx, func(d *directory) error {
		inv, err := d.scan(key)
		if err != nil || d.put(&inv, key, raw) != nil {
			return unavailable
		}
		return d.verify(inv, key, raw)
	})
}

func (a adminImages) Get(ctx context.Context, key seal) ([]byte, error) {
	if !valid(key) {
		return nil, unavailable
	}
	var raw []byte
	err := a.locked(ctx, func(d *directory) error {
		inv, err := d.scan(key)
		if err != nil || inv.raw == nil {
			return unavailable
		}
		raw = inv.raw
		return nil
	})
	if err != nil {
		return nil, err
	}
	return raw, nil
}

type dataStore struct {
	storage
	anchor dataAnchor
}

// Expose only independent reads of the external slot to datajournal.
type dataAnchor struct{ slot clonejournal.Anchor }

func (dataAnchor) Format(f fmt.State, _ rune) { fmt.Fprint(f, "[private journal anchor]") }

func (a dataAnchor) Load(ctx context.Context) (datajournal.Seal, error) {
	if ctx == nil || ctx.Err() != nil {
		return datajournal.Seal{}, unavailable
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	got, err := a.slot.Load(ctx)
	if err != nil || ctx.Err() != nil || got != (seal{}) && !valid(got) {
		return datajournal.Seal{}, unavailable
	}
	return datajournal.Seal(got), nil
}

// Data opens the store and independent anchor reader as a pair. Only a
// separately provisioned virgin slot with an empty directory may start
// a journal. Loss or suspected restore must be an error from the slot.
func Data(dir string, slot clonejournal.Anchor) (datajournal.Store, datajournal.Anchor, error) {
	if slot == nil || reflect.ValueOf(slot).Kind() == reflect.Pointer && reflect.ValueOf(slot).IsNil() {
		return nil, nil, unavailable
	}
	id, err := inspect(dir)
	if err != nil {
		return nil, nil, unavailable
	}
	s := dataStore{storage{dir, id, "data", dataMax}, dataAnchor{slot}}
	if _, err := s.Load(context.Background()); err != nil {
		return nil, nil, unavailable
	}
	return s, s.anchor, nil
}

// scan enforces a single complete sequence from 1. Require the exact seal
// at its end. Even a well-formed extra image could indicate slot rollback
// or an interrupted CAS. Never select by directory order or generation alone.
func (d *directory) current(key seal) (inventory, error) {
	inv, err := d.scan(key)
	if err != nil {
		return inventory{}, unavailable
	}
	if key == (seal{}) && len(inv.files) == 0 {
		return inv, nil
	}
	if inv.raw == nil || key.Generation != uint64(len(inv.files)-1) {
		return inventory{}, unavailable
	}
	return inv, nil
}

func (s dataStore) Load(ctx context.Context) ([]byte, error) {
	var raw []byte
	err := s.locked(ctx, func(d *directory) error {
		key, err := s.anchor.Load(d.ctx)
		if err != nil {
			return unavailable
		}
		inv, err := d.current(seal(key))
		if err != nil {
			return unavailable
		}
		if again, err := s.anchor.Load(d.ctx); err != nil || again != key ||
			d.verify(inv, seal(key), inv.raw) != nil {
			return unavailable
		}
		raw = inv.raw
		return nil
	})
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func (s dataStore) CompareAndSwap(ctx context.Context, old, next datajournal.Seal, image []byte) error {
	if next.Generation != old.Generation+1 || !s.accepts(seal(next), image) {
		return unavailable
	}
	// No external callback can change the bytes we checked.
	raw := bytes.Clone(image)
	return s.locked(ctx, func(d *directory) error {
		if got, err := s.anchor.Load(d.ctx); err != nil || got != old {
			return unavailable
		}
		inv, err := d.current(seal(old))
		if err != nil || d.put(&inv, seal(next), raw) != nil {
			return unavailable
		}
		if got, err := s.anchor.Load(d.ctx); err != nil || got != old ||
			d.verify(inv, seal(next), raw) != nil || d.ctx.Err() != nil {
			return unavailable
		}
		// The external CAS is the only commit point. There is no local
		// promotion step to repeat or undo, even after a lost reply.
		if s.anchor.slot.CompareAndSwap(d.ctx, seal(old), seal(next)) != nil {
			return unavailable
		}
		if got, err := s.anchor.Load(d.ctx); err != nil || got != next {
			return unavailable
		}
		return d.verify(inv, seal(next), raw)
	})
}
