package syncflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/remoteselect"
)

func TestPushVetoesEncryptedHistoryAfterIntegration(t *testing.T) {
	for _, mode := range []string{"new key", "retired key", "late marker"} {
		t.Run(mode, func(t *testing.T) {
			f := newPushFixture(t, false)
			before := f.tip(t)
			// Model an integration after the initial CLI preflight, without
			// any real transport or reliance on key validation in the checker.
			if mode != "late marker" {
				dir := filepath.Join(f.local, "topics", ".engram", "pubkeys")
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				key := filepath.Join(dir, "test.pub")
				if err := os.WriteFile(key, []byte("synthetic\n"), 0600); err != nil {
					t.Fatal(err)
				}
				f.commit(t, f.local, "Introduce key")
				if mode == "retired key" {
					if err := os.Remove(key); err != nil {
						t.Fatal(err)
					}
					f.commit(t, f.local, "Retire key")
				}
			}
			pusher := NewPusher()
			observations := 0
			pusher.run = func(_ context.Context, _, _ string, _ []string, args ...string) commandResult {
				switch subcommand(args) {
				case "config":
					return commandResult{started: true, status: 1}
				case "ls-remote":
					observations++
					return commandResult{started: true}
				default:
					t.Fatalf("unexpected dispatch: %s", subcommand(args))
					return commandResult{}
				}
			}
			pusher.afterObserve = func(remoteselect.Selection, *string) {
				if mode != "late marker" {
					t.Fatal("keyed history reached observation")
				}
				if err := os.WriteFile(filepath.Join(f.local, ".git", "engram-encrypted-v1"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			result, err := pusher.Push(t.Context(), openTestStore(t, f.local), "origin", "main")
			if result != nil || KindOf(err) != ErrorRepository || !strings.Contains(err.Error(), "plaintext") {
				t.Fatalf("expected publication veto, got %#v, %v", result, err)
			}
			if mode == "late marker" {
				if observations != 1 || f.tip(t) != before {
					t.Fatal("did not recheck after observation")
				}
			} else if observations != 0 || f.tip(t) == before {
				t.Fatal("did not veto integrated history before observation")
			}
		})
	}
}
