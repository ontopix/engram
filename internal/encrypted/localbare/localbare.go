// Package localbare implements a disposable, local-only outergit transport
// for the synthetic macOS ARM64 experiment. It grants no permissions.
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

// Create initializes outer.git in an empty, owner-only harness reservation
// directly under /private/tmp. It never adopts an existing repository.
// Discard the whole reservation on failure.
func Create(ctx context.Context, dir string, b outergit.Binding) (Identity, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return create(ctx, dir, b)
}

// Open opens a fresh client handle from previously trusted inputs. There is
// no discovery, initialization, repair or trust on first use.
func Open(ctx context.Context, dir string, b outergit.Binding, pin Identity) (outergit.Transport, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if pin == (Identity{}) {
		return nil, outergit.ErrInvalid
	}
	return open(ctx, dir, b, pin)
}
