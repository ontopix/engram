//go:build ed25519lab && !ios

package keyvault

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/wire"
)

func TestNativeSigningPoints(t *testing.T) {
	ctx := t.Context()
	path := os.Getenv("ENGRAM_ED25519_LAB_HELPER")
	pin, err := hex.DecodeString(os.Getenv("ENGRAM_ED25519_LAB_SHA256"))
	if path == "" || err != nil || len(pin) != sha256.Size {
		t.Fatal("supply the reviewed helper and its independent SHA-256 pin")
	}
	validate := wire.SodiumLabValidator(ctx, path, [sha256.Size]byte(pin), 3*time.Second)
	p := native(t)
	dir, master := temp(t), testMaster(t)
	pub, err := Create(ctx, dir, master, p, "owner")
	must(t, err)
	k, err := Open(ctx, dir, master, p)
	must(t, err)
	defer k.Destroy()
	check := func(a ed25519.PublicKey, key ed25519.PrivateKey) {
		msg := []byte("synthetic signing point check")
		sig := ed25519.Sign(key, msg)
		must(t, validate([32]byte(a)))
		must(t, validate([32]byte(sig[:32])))
		if !ed25519.Verify(a, msg, sig) {
			t.Fatal("signature equation failed")
		}
	}
	check(pub.Writer, k.Writer)
	check(pub.Administrator, k.Administrator)
}
