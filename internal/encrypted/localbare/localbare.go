// Package localbare implements a local-only outergit transport for synthetic
// data. It grants no permissions.
package localbare

import (
	"context"
	"time"

	"github.com/ontopix/engram/internal/encrypted/outergit"
)

// Identity pins a particular physical reservation, repository and Binding.
// Keep it independently of the destination. It is not a freshness proof.
type Identity [32]byte

const timeout = 30 * time.Second

type mode uint8

const (
	laboratory mode = iota
	persistent
)

// Create initializes outer.git in an empty, owner-only harness reservation
// directly under /private/tmp on Darwin or /tmp on Linux. It never adopts
// an existing repository. Discard the whole reservation on failure.
func Create(ctx context.Context, dir string, b outergit.Binding) (Identity, error) {
	return laboratory.create(ctx, dir, b)
}

// Open opens a fresh lab handle from previously trusted inputs. There is
// no discovery, initialization, repair or trust on first use.
func Open(ctx context.Context, dir string, b outergit.Binding, pin Identity) (outergit.Transport, error) {
	return laboratory.open(ctx, dir, b, pin)
}

// CreatePersistent initializes outer.git in an existing, empty, dedicated
// 0700 directory outside repositories. Use an absolute, symlink-free path.
// Keep the resulting pin in protected controller storage outside dir.
func CreatePersistent(ctx context.Context, dir string, b outergit.Binding) (Identity, error) {
	return persistent.create(ctx, dir, b)
}

// OpenPersistent reopens only a reservation pinned by CreatePersistent.
// Every operation rechecks the location, pin and closed repository layout.
func OpenPersistent(ctx context.Context, dir string, b outergit.Binding, pin Identity) (outergit.Transport, error) {
	return persistent.open(ctx, dir, b, pin)
}

func (m mode) create(ctx context.Context, dir string, b outergit.Binding) (Identity, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return create(ctx, dir, b, m)
}

func (m mode) open(ctx context.Context, dir string, b outergit.Binding, pin Identity) (outergit.Transport, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if pin == (Identity{}) {
		return nil, outergit.ErrInvalid
	}
	return open(ctx, dir, b, pin, m)
}
