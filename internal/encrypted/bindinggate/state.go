//go:build darwin && arm64 && !ios

package bindinggate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"math"

	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

const (
	version   = "bindinggate/e7-1/" + wire.Profile
	maxBytes  = 128 << 10
	maxGrants = 128
	active    = "active"
	revoked   = "revoked"
)

// Only the protected store sees this encoding. The version, full pin,
// physical identities, clock floor and tombstones share one external seal.
type storedPin Pin
type storedRequest Request
type permission struct {
	Request storedRequest
	Branch  [32]byte
	Status  string
}

type image struct {
	Version     string
	Generation  uint64
	Pin         storedPin
	Physical    [32]byte
	TimeFloor   int64
	Permissions []permission
}

type session struct {
	image
	seal datajournal.Seal
}

func (im image) valid(p Pin) bool {
	if im.Version != version || im.Generation == 0 || Pin(im.Pin) != p ||
		im.TimeFloor <= 0 || im.Physical == ([32]byte{}) || im.Permissions == nil || len(im.Permissions) > maxGrants {
		return false
	}
	seen := make(map[string]bool)
	for _, v := range im.Permissions {
		r := Request(v.Request)
		if !r.valid(p) || seen[r.ID] || v.Branch == ([32]byte{}) || v.Status != active && v.Status != revoked {
			return false
		}
		seen[r.ID] = true
	}
	return true
}

func (g Gate) open(ctx context.Context, fresh bool) (*session, error) {
	if ctx.Err() != nil {
		return nil, ErrState
	}
	seal, err := g.Anchor.Load(ctx)
	if err != nil {
		return nil, ErrState
	}
	raw, err := g.Store.Load(ctx)
	if err != nil || len(raw) > maxBytes || ctx.Err() != nil {
		return nil, ErrState
	}
	if fresh {
		if raw != nil || seal != (datajournal.Seal{}) {
			return nil, ErrState
		}
		return &session{image: image{Version: version, Pin: storedPin(g.Pin), Permissions: []permission{}}}, nil
	}
	var im image
	if seal.Generation == 0 || sha256.Sum256(raw) != seal.Digest || json.Unmarshal(raw, &im) != nil ||
		im.Generation != seal.Generation || !im.valid(g.Pin) {
		return nil, ErrState
	}
	// Reject duplicate fields, unknown fields, defaults and noncanonical
	// encodings even if a buggy host persisted and sealed them.
	canonical, err := json.Marshal(im)
	if err != nil || !bytes.Equal(raw, canonical) {
		return nil, ErrState
	}
	latest, err := g.Anchor.Load(ctx)
	if err != nil || seal != latest || ctx.Err() != nil {
		return nil, ErrState
	}
	return &session{im, seal}, nil
}

func (s *session) recheck(ctx context.Context, g Gate) error {
	again, err := g.open(ctx, false)
	if err != nil || s.seal != again.seal {
		return ErrState
	}
	return nil
}

func (s *session) commit(ctx context.Context, g Gate) error {
	if ctx.Err() != nil || s.Generation == math.MaxUint64 {
		return ErrState
	}
	s.Generation++
	if !s.valid(g.Pin) {
		return ErrState
	}
	raw, err := json.Marshal(s.image)
	if err != nil || len(raw) > maxBytes {
		return ErrState
	}
	next := datajournal.Seal{Generation: s.Generation, Digest: sha256.Sum256(raw)}
	if g.Store.CompareAndSwap(ctx, s.seal, next, raw) != nil {
		return ErrState
	}
	s.seal = next
	return s.recheck(ctx, g)
}

// A deadline reached once must stay reached even after a clock rollback.
// Persist a newer floor before returning an expiry or invoking providers.
func (s *session) clock(ctx context.Context, g Gate, expires int64) error {
	now, err := g.Host.Now(ctx)
	if err != nil || now <= 0 || now < s.TimeFloor || ctx.Err() != nil {
		return ErrTime
	}
	if g.observe != nil && g.observe(now) != nil {
		return ErrTime
	}
	if now > s.TimeFloor {
		s.TimeFloor = now
		if s.Generation != 0 {
			if err = s.commit(ctx, g); err != nil {
				return err
			}
		}
	}
	if expires != 0 && now >= expires {
		return ErrTime
	}
	return nil
}

// Persistence and read-back can themselves cross a deadline. Match E6's
// bounded time check at handoff. No blocking call follows a stable sample.
func (s *session) final(ctx context.Context, g Gate, expires int64) error {
	if err := s.recheck(ctx, g); err != nil {
		return err
	}
	for range 3 {
		before := s.TimeFloor
		if err := s.clock(ctx, g, expires); err != nil {
			return err
		}
		if before == s.TimeFloor {
			return nil
		}
	}
	return ErrTime
}

func (s *session) lookup(id string) *permission {
	for i := range s.Permissions {
		if s.Permissions[i].Request.ID == id {
			return &s.Permissions[i]
		}
	}
	return nil
}

func (s *session) allowed(step Step, r Request) error {
	pin := Pin(s.Pin)
	if step == Enrollment {
		if !id(r.Tip, gitraw.ObjectFormat(pin.Target.Inner).HexWidth()) {
			return ErrBinding
		}
		return nil
	}
	if step != Revocation && !r.valid(pin) {
		return ErrDenied
	}
	if v := s.lookup(r.ID); v != nil {
		if v.Status != active {
			return ErrDenied
		}
		if step == Revocation {
			return nil
		}
		granted := Request(v.Request)
		if granted.Mode == Automatic {
			granted.Tip = r.Tip
		}
		if step == Use && granted == r {
			return nil
		}
		return ErrDenied
	}
	if step == Issuance && len(s.Permissions) < maxGrants {
		return nil
	}
	return ErrDenied
}
