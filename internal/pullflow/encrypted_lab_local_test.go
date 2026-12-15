//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package pullflow

import (
	"testing"

	"github.com/ontopix/engram/internal/encrypted/offlinepull/localrepo"
)

func TestEncryptedCommandRejectsTransportBeforeStart(t *testing.T) {
	root := t.TempDir()
	for _, verb := range []string{"fetch", "ls-remote", "push", "send-pack", "remote", "upload-pack", "-c", "--git-dir=."} {
		got := encryptedCommand(t.Context(), localrepo.Git, root, nil, nil, verb)
		if got.started || got.err != ErrUnrelated {
			t.Fatalf("unexpected dispatch for %q", verb)
		}
	}
}
