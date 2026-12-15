//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package labsign

import (
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/wire"
)

func TestNativeRequiresProviderInOrdinaryBuild(t *testing.T) {
	if _, err := NewNative(t.Context(), pub(1), "ed25519check", [32]byte{1}, time.Second); err != wire.ErrCapability {
		t.Fatal("accepted implicit helper lookup")
	}
}
