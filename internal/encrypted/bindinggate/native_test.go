//go:build darwin && arm64 && !ios && ed25519lab

package bindinggate

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/labsign"
)

// Explicit E0 lab opt-in only. Neither executable nor pin comes from Git.
// The synthetic administrator has no authority outside this fixture.
func TestNativeProviderRecheck(t *testing.T) {
	if os.Getenv("ENGRAM_TEST_NATIVE_CROSS") != "1" {
		t.Skip("native lab opt-in required")
	}
	ctx := t.Context()
	ageDir, helper := os.Getenv("ENGRAM_TEST_AGE_DIR"), os.Getenv("ENGRAM_ED25519_LAB_HELPER")
	digest, err := hex.DecodeString(os.Getenv("ENGRAM_ED25519_LAB_SHA256"))
	if err != nil || len(digest) != sha256.Size || ageDir == "" || helper == "" {
		t.Fatal("missing native provider or pin")
	}
	pin := [32]byte(digest)
	seed := sha256.Sum256([]byte("disposable bindinggate synthetic test"))
	root := ed25519.NewKeyFromSeed(seed[:]).Public().(ed25519.PublicKey)
	f := newFixture(t, "sha1")
	f.g.Pin.Target.Root = hash(string(root))
	f.h.pin = f.g.Pin
	f.h.routes[0].Binding = f.g.Pin.Target.Binding
	f.g.Provider = func(ctx context.Context, p Pin) error {
		if p.Target.Root != hash(string(root)) {
			return privateErr
		}
		if _, err := labsign.NewNative(ctx, root, helper, pin, 3*time.Second); err != nil {
			return err
		}
		_, err := ageprovider.Open(ctx, ageDir)
		return err
	}
	r := f.enroll(t, Automatic)
	before := snapshot(t, f.g.Pin.Path)
	pin[0] ^= 1
	if f.g.Preflight(ctx, r) != ErrCapability {
		t.Fatal("substituted pin accepted")
	}
	pin = [32]byte{}
	if f.g.Preflight(ctx, r) != ErrCapability {
		t.Fatal("missing pin accepted")
	}
	pin = [32]byte(digest)
	ageDir = privateDir(t)
	if f.g.Preflight(ctx, r) != ErrCapability {
		t.Fatal("missing age accepted")
	}
	if before != snapshot(t, f.g.Pin.Path) {
		t.Fatal("provider failure changed local state")
	}
}
