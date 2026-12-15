//go:build ed25519lab && ((darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64)))

package labsign

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

func nativeInputs(t *testing.T) (string, [sha256.Size]byte) {
	t.Helper()
	path := os.Getenv("ENGRAM_ED25519_LAB_HELPER")
	pin, err := hex.DecodeString(os.Getenv("ENGRAM_ED25519_LAB_SHA256"))
	if path == "" || err != nil || len(pin) != sha256.Size {
		t.Fatal("the native test requires a reviewed helper and independent SHA-256 pin")
	}
	return path, [sha256.Size]byte(pin)
}

func TestNativeRoundTrip(t *testing.T) {
	path, pin := nativeInputs(t)
	ctx := t.Context()
	p := require(NewNative(ctx, pub(1), path, pin, 3*time.Second))
	roundTrip(t, fixture(), p)
	proofRoundTrip(t, p, nil)
	evidenceRoundTrip(t, p)
	pin[0] ^= 1
	if _, err := NewNative(ctx, pub(1), path, pin, time.Second); err != wire.ErrCapability {
		t.Fatal("wrong helper pin")
	}
}

func TestNativeOutsideIntersection(t *testing.T) {
	ctx := t.Context()
	path, pin := nativeInputs(t)
	// Synthetic public known answer for fixture A1. With A = B (the
	// standard base point), R = identity and S = the public challenge
	// SHA-512(R || A || A1) reduced modulo L, the direct equation holds.
	// No secret material or alternate signer is needed for this vector.
	a := require(hex.DecodeString("58" + strings.Repeat("66", 31)))
	e := fixture().line[0]
	e.Signature = require(hex.DecodeString("01" + strings.Repeat("00", 31) +
		"9392597152edd8de7927766a0c8b93d73e34379f8447ad95523b659227b1f503"))
	e.ID = require(outergit.CommitID(gitraw.SHA256, "", e.Envelope))
	if !ed25519.Verify(a, e.Record, e.Signature) {
		t.Fatal("reassess the Go-valid identity-R vector")
	}
	p := require(NewNative(ctx, a, path, pin, 3*time.Second))
	record := require(wire.ParseRecord(e.Record))
	raw, sig, err := p.Sign(ctx, record, a, func(context.Context, string, []byte) ([]byte, error) {
		return e.Signature, nil
	})
	if err != wire.ErrSignature || raw != nil || sig != nil {
		t.Fatal("identity R released for publication")
	}
	if h, err := p.VerifyAdmin(ctx, binding, budget, []outergit.Entry{e}); h != nil || err != wire.ErrSignature {
		t.Fatal("identity R accepted")
	}
	v := require(p.NewReceiver(ctx, binding, budget, wire.RestrictiveFloor{Creation: true}))
	if hold, err := v.Step(ctx, e); hold != nil || err != wire.ErrSignature || v.Finish() != err {
		t.Fatal("identity R triggered a freeze")
	}

	// Same public mixed-order vector as tools/encrypted-transport/test_verify.py.
	// Both points are outside the lab domain despite a valid Go equation.
	mixed := require(hex.DecodeString("eca00a6a1b1f522ff2217691059915b097b73bc69bef396c36ddcd559b79e2b0"))
	sig = require(hex.DecodeString("b797b156efcd45a4e2454d2fd0b21438b3ccd80d4c7fd1d1b2c8e55bd4ed4a94" +
		"e9b7cf1e350cd785cce13fc14bc3451e2f8197068e926d9bf4a6b13021303004"))
	if !ed25519.Verify(mixed, []byte("use ristretto255 4"), sig) {
		t.Fatal("reassess the Go-valid mixed-order vector")
	}
	if _, err := NewNative(ctx, mixed, path, pin, time.Second); err != wire.ErrKey || p.checkR(ctx, sig) != wire.ErrSignature {
		t.Fatal("mixed order admitted")
	}
}
