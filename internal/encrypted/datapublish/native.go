//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package datapublish

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/labsign"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

// Config contains independent controller pins. Now supplies protected,
// nondecreasing Unix seconds, including the host's retained time floor.
type Config struct {
	Binding             evidence.Binding
	Root                ed25519.PublicKey
	PointHelper, AgeDir string
	PointPin            [32]byte
	Bundle              bundle.Codec
	Limits              wire.Limits
	Now                 func(context.Context) (int64, error)
}

func (Config) Format(s fmt.State, _ rune)   { redact(s) }
func (Config) MarshalJSON() ([]byte, error) { return nil, ErrDenied }

// Open is the only constructor. Bind the strict profile and private audit
// to the same pinned root. Neither provider is selected by the outer line.
func Open(ctx context.Context, c Config) (*Publisher, error) {
	b := c.Binding
	if len(c.Root) != ed25519.PublicKeySize || digest(c.Root) != b.Root ||
		!identifier(b.Channel, 32) || !identifier(b.Destination, 64) ||
		gitraw.ObjectFormat(b.Inner).RawWidth() == 0 || gitraw.ObjectFormat(b.Outer).RawWidth() == 0 {
		return nil, ErrInvalid
	}
	if c.Now == nil || c.Bundle.Scratch == "" {
		return nil, ErrCapability
	}
	// Keep tighter controller budgets. Never enlarge the synthetic lab.
	l, max := &c.Bundle.Limits, bundle.SyntheticLimits()
	if l.PackageBytes > max.PackageBytes || l.ObjectBytes > max.ObjectBytes ||
		l.ExpandedBytes > max.ExpandedBytes || l.DiskBytes > max.DiskBytes ||
		l.Objects > max.Objects || l.Reads > max.Reads || l.Commits > max.Commits ||
		l.Records > max.Records || l.Timeout > max.Timeout ||
		c.Limits.Records < 3 || c.Limits.Bytes <= 0 {
		return nil, ErrLimit
	}
	c.Limits.Records = min(c.Limits.Records, 512)
	c.Limits.Bytes = min(c.Limits.Bytes, 96<<20)
	profile, err := labsign.NewNative(ctx, c.Root, c.PointHelper, c.PointPin, 3*time.Second)
	if err != nil {
		return nil, failure(ctx, err)
	}
	age, err := ageprovider.Open(ctx, c.AgeDir)
	if err != nil {
		return nil, failure(ctx, err)
	}
	return &Publisher{binding: b, admin: hex.EncodeToString(c.Root), profile: profile,
		age: age, codec: c.Bundle, limits: c.Limits, now: c.Now}, nil
}
