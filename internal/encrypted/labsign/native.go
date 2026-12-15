//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package labsign

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"time"

	"github.com/ontopix/engram/internal/encrypted/wire"
)

// NewNative admits the pinned root immediately. Supply the reviewed helper
// path and digest independently of the repository. The validator rechecks
// the pinned image even for a repeated point in the same operation.
func NewNative(ctx context.Context, root ed25519.PublicKey, helper string, pin [sha256.Size]byte, timeout time.Duration) (Profile, error) {
	return newProfile(ctx, root, func(call context.Context) wire.PointValidator {
		return wire.SodiumLabValidator(call, helper, pin, timeout)
	})
}
