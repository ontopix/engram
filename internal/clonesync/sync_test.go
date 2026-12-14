package clonesync

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/networkgit"
)

func TestDefaultBackoffIsBoundedAndGrows(t *testing.T) {
	for attempt := 0; attempt <= 12; attempt++ {
		base := 200 * time.Millisecond << min(max(attempt, 1)-1, 4)
		base = min(base, 2*time.Second)
		for range 50 {
			wait := DefaultBackoff(attempt)
			if wait < base*3/4 || wait > base*5/4 {
				t.Fatalf("attempt %d wait %v outside [%v, %v]", attempt, wait, base*3/4, base*5/4)
			}
		}
	}
}

func TestNetworkReasonRefinesOnlyNetworkErrors(t *testing.T) {
	cases := []struct {
		kind ErrorKind
		err  error
		want Reason
	}{
		{ErrorNetwork, fmt.Errorf("observe: %w", networkgit.ErrTimeout), ReasonTimeout},
		{ErrorNetwork, errors.New("fatal: Authentication failed for 'https://example.test/x.git/'"), ReasonAuth},
		{ErrorNetwork, errors.New("fatal: could not read Username for 'https://example.test': terminal prompts disabled"), ReasonAuth},
		{ErrorNetwork, errors.New("git@example.test: Permission denied (publickey)."), ReasonAuth},
		{ErrorNetwork, errors.New("The requested URL returned error: 403"), ReasonAuth},
		{ErrorNetwork, errors.New("Could not resolve host: example.test"), ReasonNone},
		{ErrorRepository, errors.New("authentication failed"), ReasonNone},
		{ErrorNetwork, nil, ReasonNone},
	}
	for _, test := range cases {
		if got := networkReason(test.kind, test.err); got != test.want {
			t.Errorf("networkReason(%s, %v) = %q, want %q", test.kind, test.err, got, test.want)
		}
	}
}

func TestSyncRejectsAttemptBoundsBeforeTouchingTheStore(t *testing.T) {
	syncer := &Syncer{}
	if _, err := syncer.Sync(t.Context(), t.TempDir(), Options{}); err == nil {
		t.Fatal("a synchronizer without engines ran")
	}
	for _, attempts := range []int{-1, 11} {
		syncer := New(nil)
		_, err := syncer.Sync(t.Context(), t.TempDir(), Options{MaxAttempts: attempts})
		var typed *Error
		if !errors.As(err, &typed) || typed.Kind != ErrorUsage {
			t.Fatalf("attempts %d: %v", attempts, err)
		}
	}
}
