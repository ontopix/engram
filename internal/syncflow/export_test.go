package syncflow

import (
	"context"
	"testing"
)

// TrustTestCA makes pusher's Git commands trust a fixture certificate
// authority. It exists only in this package's tests, so that external tests
// can drive a real HTTPS remote without any production configuration seam.
func TrustTestCA(pusher *Pusher, caFile string) {
	pusher.run = func(ctx context.Context, executable, root string, environment []string, arguments ...string) commandResult {
		return runGitCommand(ctx, executable, root, environment, append([]string{"-c", "http.sslCAInfo=" + caFile}, arguments...)...)
	}
}

// NewPushFixtureForTest returns a managed clone whose origin is a bare
// remote, and the directory that holds that remote.
func NewPushFixtureForTest(t *testing.T) (local, remoteParent string) {
	fixture := newPushFixture(t, true)
	return fixture.local, fixture.root
}
