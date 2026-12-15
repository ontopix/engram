//go:build (darwin && arm64) || (linux && (amd64 || arm64))

package checkout

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/checkout/host"
	"github.com/ontopix/engram/internal/gitraw"
)

// DestinationID commits to the exact approved absolute path and the physical
// private parent. It is stable across the move. Branch is pinned separately.
func DestinationID(destination string) (string, error) {
	if len(destination) > 1024 {
		return "", ErrLimit
	}
	parent, err := privateParent(destination)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	fmt.Fprintf(h, "engram-e4-checkout\x00%s\x00%s", destination, parent)
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// VerifyInstalled inspects only the moved checkout. The controller supplies
// the protected receipt of a successful Stage and its exact original inputs.
// No Git process may see an unrecognized checkout, even during recovery.
func VerifyInstalled(ctx context.Context, destination, branch string, expected bundle.Range, receipt Receipt) error {
	if ctx == nil || !receipt.valid() || !expected.Tip.Valid() || len(branch) > 1024 || len(destination) > 1024 {
		return ErrInvalid
	}
	// A large verified range may require tens of thousands of durable
	// loose writes or a cold audit. Keep the range deadline for this phase.
	ctx, cancel := context.WithTimeout(ctx, bundle.ScopedLimits().Timeout)
	defer cancel()
	if ctx.Err() != nil {
		return failure(ctx, ErrCanceled)
	}
	parent, err := privateParent(destination)
	if err != nil {
		return err
	}
	original := filepath.Join(filepath.Dir(destination), receipt.Name)
	if err := absent(original); err != nil {
		return err
	}
	s := stage{destination: destination, parent: parent, receipt: receipt, installed: true}
	if err := s.acquire(false); err != nil {
		return err
	}
	defer s.close()
	// The receipt covers the exact already audited bytes, modes and physical
	// identities, including every .git entry. Reject a byte-identical copy.
	if _, err := s.match(ctx, nil); err != nil {
		return err
	}
	if !host.TrustedGit() {
		return ErrCapability
	}
	repo, err := gitraw.Discover(ctx, destination)
	if err != nil {
		return failure(ctx, ErrCapability)
	}
	// The matching receipt authenticated the entire Git directory before
	// discovery. Honor existing loose installations across an upgrade.
	packs, err := os.ReadDir(filepath.Join(destination, ".git", "objects", "pack"))
	if err != nil {
		return ErrChanged
	}
	var plan *inventoryPlan
	err = repo.WithBatch(ctx, func(reader gitraw.Reader) error {
		var err error
		plan, err = inventoryLayout(ctx, reader, expected, bundle.ScopedLimits(), len(packs) > 0)
		return err
	})
	if err != nil {
		if known, ok := err.(Error); ok {
			return known
		}
		return failure(ctx, ErrCapability)
	}
	if err := plan.audit(ctx, destination, branch); err != nil {
		return err
	}
	// A crash can separate a visible rename from its directory barrier.
	if err := syncParent(destination); err != nil {
		return ErrUncertain
	}
	if _, err := s.match(ctx, nil); err != nil {
		return err
	}
	return absent(original)
}
