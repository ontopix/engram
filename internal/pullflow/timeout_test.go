package pullflow

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/networkgit"
)

// stallingRunner blocks every network command until its context ends, as a
// transport that accepted the connection and then stopped responding would.
func stallingRunner(started chan<- struct{}) commandRunner {
	return func(ctx context.Context, executable, root string, environment []string, input []byte, arguments ...string) commandResult {
		switch arguments[0] {
		case "ls-remote", "fetch":
			if started != nil {
				select {
				case started <- struct{}{}:
				default:
				}
			}
			<-ctx.Done()
			return commandResult{started: true, status: -1, err: ctx.Err()}
		default:
			return runGitCommand(ctx, executable, root, environment, input, arguments...)
		}
	}
}

func TestPullNetworkStepTimeoutIsANetworkFailure(t *testing.T) {
	fixture := newPullFixture(t)
	before := capturePullObservableState(t, fixture.local)
	puller := New(noopWriter{})
	puller.NetworkTimeout = 50 * time.Millisecond
	puller.run = stallingRunner(nil)
	result, err := puller.Pull(t.Context(), openStore(t, fixture.local), "origin", "main")
	if result != nil || KindOf(err) != ErrorNetwork || !errors.Is(err, networkgit.ErrTimeout) || MutationOf(err) != nil {
		t.Fatalf("stalled pull = %#v, %v", result, err)
	}
	assertPullObservableState(t, fixture.local, before)
}

func TestPullCallerCancellationDuringNetworkStepStaysCancelled(t *testing.T) {
	fixture := newPullFixture(t)
	started := make(chan struct{}, 1)
	puller := New(noopWriter{})
	puller.NetworkTimeout = time.Hour
	puller.run = stallingRunner(started)
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-started
		cancel()
	}()
	result, err := puller.Pull(ctx, openStore(t, fixture.local), "origin", "main")
	if result != nil || KindOf(err) != ErrorCancelled || errors.Is(err, networkgit.ErrTimeout) {
		t.Fatalf("cancelled pull = %#v, %v", result, err)
	}
}
