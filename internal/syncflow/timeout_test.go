package syncflow

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/networkgit"
)

func TestPushObservationTimeoutIsANetworkFailure(t *testing.T) {
	fixture := newPushFixture(t, true)
	pusher := NewPusher()
	pusher.NetworkTimeout = 50 * time.Millisecond
	realRunner := recordingRunner(nil)
	pusher.run = func(ctx context.Context, executable, root string, environment []string, arguments ...string) commandResult {
		if len(arguments) != 0 && arguments[0] == "ls-remote" {
			<-ctx.Done()
			return commandResult{started: true, status: -1, err: ctx.Err()}
		}
		return realRunner(ctx, executable, root, environment, arguments...)
	}
	result, err := pusher.Push(t.Context(), openTestStore(t, fixture.local), "origin", "main")
	if result != nil || KindOf(err) != ErrorNetwork || !errors.Is(err, ErrNetwork) || !errors.Is(err, networkgit.ErrTimeout) {
		t.Fatalf("stalled observation = %#v, %v", result, err)
	}
	if fixture.remoteRefExists(t) {
		t.Fatal("remote ref created by a stalled push")
	}
}

func TestPushTimeoutAfterDispatchIsIndeterminate(t *testing.T) {
	fixture := newPushFixture(t, true)
	pusher := NewPusher()
	pusher.NetworkTimeout = 200 * time.Millisecond
	realRunner := recordingRunner(nil)
	pusher.run = func(ctx context.Context, executable, root string, environment []string, arguments ...string) commandResult {
		if len(arguments) != 0 && arguments[0] == "push" {
			refspec := arguments[len(arguments)-1]
			tip, ref, _ := strings.Cut(refspec, ":")
			trace := "packet:         push> " + strings.Repeat("0", 40) + " " + tip + " " + ref + "\\0 capabilities\n"
			<-ctx.Done()
			return commandResult{started: true, status: -1, err: ctx.Err(), stderr: []byte(trace)}
		}
		return realRunner(ctx, executable, root, environment, arguments...)
	}
	result, err := pusher.Push(t.Context(), openTestStore(t, fixture.local), "origin", "main")
	if err != nil {
		t.Fatalf("post-dispatch timeout: %v", err)
	}
	if result == nil || result.State != PushIndeterminate || result.Changed != nil {
		t.Fatalf("post-dispatch timeout result = %#v", result)
	}
}

func TestPushTimeoutBeforeDispatchIsANetworkFailure(t *testing.T) {
	fixture := newPushFixture(t, true)
	pusher := NewPusher()
	pusher.NetworkTimeout = 200 * time.Millisecond
	realRunner := recordingRunner(nil)
	pusher.run = func(ctx context.Context, executable, root string, environment []string, arguments ...string) commandResult {
		if len(arguments) != 0 && arguments[0] == "push" {
			<-ctx.Done()
			return commandResult{started: true, status: -1, err: ctx.Err()}
		}
		return realRunner(ctx, executable, root, environment, arguments...)
	}
	result, err := pusher.Push(t.Context(), openTestStore(t, fixture.local), "origin", "main")
	if result != nil || KindOf(err) != ErrorNetwork || !errors.Is(err, networkgit.ErrTimeout) {
		t.Fatalf("pre-dispatch timeout = %#v, %v", result, err)
	}
	if fixture.remoteRefExists(t) {
		t.Fatal("remote ref created by a timed-out push")
	}
}
