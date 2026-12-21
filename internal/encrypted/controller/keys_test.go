//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"os"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/keyfile"
	"github.com/ontopix/engram/internal/pubkeys"
)

// testKey generates a member key with the native provider and, when pub is
// not empty, writes its public file there.
func testKey(t *testing.T, pub string) (*keyfile.Material, pubkeys.Key) {
	t.Helper()
	m, k, err := NewKey(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Destroy)
	if pub != "" {
		if err := os.WriteFile(pub, k.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	again, err := PublicKey(t.Context(), m)
	if err != nil || string(again.Bytes()) != string(k.Bytes()) {
		t.Fatal("public key does not derive from the private key", err)
	}
	return m, k
}
