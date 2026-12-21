//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package pullflow

import (
	"context"
	"crypto/sha256"

	"github.com/ontopix/engram/internal/encrypted/offlinepull/localrepo"
	"github.com/ontopix/engram/internal/managedwrite"
)

// EncryptedWriterDigest predicts the exact configuration for a verified
// fresh reader before the controller saves writer intent. Reuse the same
// eligibility checks and transformation as PrepareScopedWriter so a
// crash after activation cannot bypass the fresh-reader policy.
func EncryptedWriterDigest(ctx context.Context, root, name, email string) ([32]byte, error) {
	if ctx == nil || ctx.Err() != nil || !encryptedIdentity(name) || !encryptedIdentity(email) {
		return [32]byte{}, managedwrite.ErrGuard
	}
	after := encryptedWriterConfig(ctx, localrepo.InspectScoped(ctx, root), name, email)
	if after == nil || freshEncryptedReader(ctx, root) == nil {
		return [32]byte{}, managedwrite.ErrGuard
	}
	return sha256.Sum256(after), nil
}
