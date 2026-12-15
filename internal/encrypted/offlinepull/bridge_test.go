//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package offlinepull

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/pullflow"
)

func TestFastForwardAndEqualInner(t *testing.T) {
	f := newFixture(t, gitraw.SHA256, false)
	// Exercise the exact E4 presentation. Never provision this synthetic
	// receiver with a writer, hook, identity or upstream.
	f.root = filepath.Join(privateDir(t), "reader")
	f.target.Root = f.root
	stage, err := checkout.Stage(t.Context(), f.received, f.target.Span, f.root, f.target.Branch)
	must(t, err)
	must(t, stage.Install(t.Context()))
	config := read(t, f.root, ".git/config")
	marker := filepath.Join(privateDir(t), "ran")
	hook := filepath.Join(f.src, ".engram/hooks/prepare-changeset/10-local.sh")
	must(t, os.MkdirAll(filepath.Dir(hook), 0700))
	must(t, os.WriteFile(hook, []byte("#!/usr/bin/env sh\necho ran > '"+marker+"'\nexit 1\n"), 0755))
	commit(t, f.src, "historical hook")
	must(t, os.Remove(hook))
	f.change(t, "")
	closure := localGit(t, f.src, "cat-file", "--batch-all-objects", "--batch-check")
	// Unreachable source objects must not cross this boundary.
	must(t, os.WriteFile(filepath.Join(f.src, "extra.bin"), []byte{1, 2, 3}, 0600))
	extra := localGit(t, f.src, "hash-object", "-w", "--no-filters", "extra.bin")
	out := f.run(t, Integrate, [32]byte{}, "fast-forwarded")
	if out.Head != out.Incoming || out.Incoming != f.target.Span.Tip || out.Outer.String() != f.target.Checkpoint.Commit ||
		out.Outer.Format() != gitraw.SHA1 || out.Head.Format() != gitraw.SHA256 {
		t.Fatal("inner and outer tips confused")
	}
	f.clean(t, out.Head)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("historical hook ran")
	}
	stored := localGit(t, f.root, "cat-file", "--batch-all-objects", "--batch-check")
	if !bytes.Equal(config, read(t, f.root, ".git/config")) || strings.Contains(stored, extra) || stored != closure {
		t.Fatal("configuration changed or unrelated object imported")
	}
	f.target.Original = out.Head
	c := &f.target.Checkpoint
	c.Revision, c.Sequence = 2, 6
	c.Policy, c.Record, c.Commit = strings.Repeat("f", 64), strings.Repeat("f", 64), strings.Repeat("6", 40)
	authorize := f.bridge.Authorize
	f.bridge.Authorize = func(context.Context, Decision) error { return errors.New("expired") }
	if _, err := f.bridge.Run(t.Context(), Integrate, f.target, f.received, [32]byte{}); err != ErrAuthority {
		t.Fatalf("equal tip skipped authority: %v", err)
	}
	f.bridge.Authorize = authorize
	final := f.bridge.Final
	f.bridge.Final = func(context.Context, Decision) error { return errors.New("expired at final check") }
	if _, err := f.bridge.Run(t.Context(), Integrate, f.target, f.received, [32]byte{}); err != ErrAuthority {
		t.Fatalf("equal tip skipped final authorization: %v", err)
	}
	f.bridge.Final = final
	equal := f.run(t, Integrate, [32]byte{}, "up-to-date")
	if equal.Outer == out.Outer || equal.Head != out.Head {
		t.Fatal("policy-only change lost")
	}
}

func TestDisjointReplay(t *testing.T) {
	f := newFixture(t, gitraw.SHA1, true)
	f.change(t, other)
	local := read(t, f.root, other)
	out := f.run(t, Integrate, [32]byte{}, "replayed")
	if out.Replayed != 1 || out.Head == out.Incoming || out.Head == f.target.Original ||
		localGit(t, f.root, "rev-parse", "HEAD^") != out.Incoming.String() ||
		!bytes.Equal(read(t, f.root, note), read(t, f.src, note)) || !bytes.Equal(read(t, f.root, other), local) {
		t.Fatal("lost replay changes or wrong parent")
	}
	f.clean(t, out.Head)
}

func TestLocalAheadAndUnrelated(t *testing.T) {
	f := newFixture(t, gitraw.SHA1, false)
	appendText(t, f.root, other, "Local")
	f.target.Original = commit(t, f.root, "ahead")
	out := f.run(t, Integrate, [32]byte{}, "up-to-date")
	if out.Head != f.target.Original || out.Incoming != f.base {
		t.Fatal("local descendant was lost")
	}
	// A second independent root is not an incremental extension, even
	// though it has exactly the same files as the initial source.
	f.src = privateDir(t)
	localGit(t, f.src, "init", "-q", "--template=", "-b", "main")
	must(t, os.CopyFS(f.src, os.DirFS("../../../examples/minimal")))
	f.received = nil
	f.target.Checkpoint.Sequence = 2
	f.receive(t, commit(t, f.src, "different root"))
	index := read(t, f.root, ".git/index")
	out = f.run(t, Integrate, [32]byte{}, "unrelated-history")
	if out.Replay != [32]byte{} {
		t.Fatal("invented a replay for unrelated histories")
	}
	f.untouched(t, index)
}

func TestConflictResolutionAndAbort(t *testing.T) {
	for _, action := range []Action{Continue, Abort} {
		t.Run(string(action), func(t *testing.T) {
			f := newFixture(t, gitraw.SHA1, true)
			appendText(t, f.root, other, "First")
			first := commit(t, f.root, "first")
			f.change(t, note)
			local := read(t, f.root, note)
			config := read(t, f.root, ".git/config")
			out := f.run(t, Integrate, [32]byte{}, "conflict")
			if out.Replayed != 1 || !slices.Equal(out.Conflicts, []string{note}) || out.Replay == [32]byte{} ||
				!bytes.Equal(read(t, f.root, note), read(t, f.src, note)) || localGit(t, f.root, "rev-parse", "main") != f.target.Original.String() {
				t.Fatal("partial changeset or lost conflict")
			}
			run := func(a Action, key [32]byte, want error) {
				t.Helper()
				_, err := f.bridge.Run(t.Context(), a, f.target, f.received, key)
				if err != want {
					t.Fatalf("%s: got %v, want %v", a, err, want)
				}
			}
			run(Integrate, [32]byte{}, ErrBlocked)
			run(action, [32]byte{1}, ErrBlocked)
			recovery := filepath.Join(f.root, ".git/engram/replay/transition-v1.json")
			must(t, os.WriteFile(recovery, []byte("pending"), 0600))
			run(action, out.Replay, ErrBlocked)
			must(t, os.Remove(recovery))
			old := f.target.Checkpoint.Commit
			f.target.Checkpoint.Commit = strings.Repeat("7", 64)
			run(action, out.Replay, ErrBlocked)
			f.target.Checkpoint.Commit = old
			appendText(t, f.root, note, "Authorized resolution")
			run(action, out.Replay, ErrBlocked)
			resolved := read(t, f.root, note)
			localGit(t, f.root, "add", note)
			index := read(t, f.root, ".git/index")
			authorize := f.bridge.Authorize
			f.bridge.Authorize = func(context.Context, Decision) error { return errors.New("no draft approval") }
			run(action, out.Replay, ErrAuthority)
			f.bridge.Authorize = authorize
			guard := f.bridge.Guard
			f.bridge.Guard = func(ctx context.Context, d Decision) error {
				if d.Action != action || d.Common != f.base || !slices.Equal(d.Transform, []gitraw.OID{first, f.target.Original}) {
					t.Fatal("guard did not see original range")
				}
				must(t, guard(ctx, d))
				return errors.New("hold")
			}
			run(action, out.Replay, ErrGuard)
			f.bridge.Guard = guard
			final := f.bridge.Final
			checks := 0
			f.bridge.Final = func(ctx context.Context, d Decision) error {
				must(t, final(ctx, d))
				if d.Action != action || d.Replay != out.Replay || d.Index != sha256.Sum256(index) ||
					d.Common != f.base || !slices.Equal(d.Transform, []gitraw.OID{first, f.target.Original}) {
					t.Fatal("final resolution decision changed")
				}
				checks++
				if checks == 2 {
					return errors.New("authorization expired during replay inspection")
				}
				return nil
			}
			run(action, out.Replay, ErrAuthority)
			f.bridge.Final = final
			if localGit(t, f.root, "rev-parse", "main") != f.target.Original.String() ||
				localGit(t, f.root, "rev-parse", "HEAD") != out.Head.String() {
				t.Fatal("late denial moved the original or private branch")
			}
			if !bytes.Equal(index, read(t, f.root, ".git/index")) || !bytes.Equal(resolved, read(t, f.root, note)) {
				t.Fatal("blocked resolution lost a draft")
			}
			want := "replayed"
			if action == Abort {
				want = "aborted"
			}
			done := f.run(t, action, out.Replay, want)
			if action == Abort {
				if done.Head != f.target.Original || !bytes.Equal(local, read(t, f.root, note)) {
					t.Fatal("abort lost original")
				}
			} else if done.Head == out.Incoming || done.Replayed != 2 || !bytes.Equal(resolved, read(t, f.root, note)) {
				t.Fatal("staged resolution lost")
			}
			if !bytes.Equal(config, read(t, f.root, ".git/config")) {
				t.Fatal("writer config changed")
			}
			f.clean(t, done.Head)
			run(action, out.Replay, ErrBlocked)
			store, err := managedread.Open(t.Context(), f.root)
			must(t, err)
			if active, err := pullflow.Active(store.Repository()); err != nil || active != nil {
				t.Fatal("stale replay")
			}
		})
	}
}
