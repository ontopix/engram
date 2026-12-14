//go:build darwin && arm64 && !ios && ed25519lab

package offlinepull

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/advisorylock"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/journal"
	"github.com/ontopix/engram/internal/rendezvous"
	"github.com/ontopix/engram/internal/syncstate"
)

func TestClosedInputs(t *testing.T) {
	f := newFixture(t, gitraw.SHA1, false)
	f.change(t, "")
	index := read(t, f.root, ".git/index")
	reject := func(b Bridge, target Target, received *bundle.Verified, wait error) {
		t.Helper()
		_, err := b.Run(t.Context(), Integrate, target, received, [32]byte{})
		if err != wait {
			t.Fatalf("got %v, want %v", err, wait)
		}
	}
	reject(f.bridge, f.target, nil, ErrInvalid)
	reject(f.bridge, f.target, f.exported, ErrInvalid)
	reject(Bridge{Local: f.bridge.Local, Guard: f.bridge.Guard}, f.target, f.received, ErrInvalid)
	reject(Bridge{Local: f.bridge.Local, Authorize: f.bridge.Authorize}, f.target, f.received, ErrInvalid)
	for _, change := range []func(*Target){
		func(x *Target) { x.OperationID = "" },
		func(x *Target) { x.OperationID = strings.Repeat("f", 32) },
		func(x *Target) { x.Span.Digest = strings.Repeat("d", 64) },
		func(x *Target) { x.Span.Base = gitraw.OID{} },
		func(x *Target) { x.Checkpoint.Tip = x.Original.String() },
		func(x *Target) { x.Checkpoint.Inner = x.Checkpoint.Outer },
		func(x *Target) { x.Checkpoint.Commit = x.Checkpoint.Tip },
		func(x *Target) { x.Checkpoint.Target = strings.Repeat("f", 64) },
		func(x *Target) { x.Checkpoint.Policy = "" },
		func(x *Target) { x.Checkpoint.Revision = 0 },
	} {
		changed := f.target
		change(&changed)
		reject(f.bridge, changed, f.received, ErrInvalid)
	}
	other := f.target
	other.Checkpoint.Channel = strings.Repeat("f", 32)
	b := f.bridge
	b.Authorize = func(ctx context.Context, d Decision) error {
		if d.Target != f.target {
			return errors.New("wrong channel")
		}
		return nil
	}
	reject(b, other, f.received, ErrAuthority)
	for _, v := range []any{f.target, Decision{Target: f.target}, Result{Head: f.base, Incoming: f.target.Span.Tip}} {
		if _, err := json.Marshal(v); err == nil || strings.Contains(fmt.Sprintf("%#v", v), f.base.String()) {
			t.Fatal("private evidence escaped")
		}
	}
	lock, err := advisorylock.TryAcquire(syncstate.OperationLockPath(filepath.Join(f.root, ".git")), "other")
	must(t, err)
	reject(f.bridge, f.target, f.received, ErrBlocked)
	must(t, lock.Release())
	f.untouched(t, index)
}

func TestProtectedAlreadySatisfied(t *testing.T) {
	f := newFixture(t, gitraw.SHA1, true)
	appendText(t, f.root, note, "Incoming")
	f.target.Original = commit(t, f.root, "locally accepted")
	f.change(t, "")
	index := read(t, f.root, ".git/index")
	want := []gitraw.OID{f.target.Original}
	if f.target.Original == f.target.Span.Tip {
		t.Fatal("expected divergent commits")
	}
	original := f.bridge
	for _, test := range []struct {
		name      string
		deny      int
		authority bool
		want      error
	}{
		{"held", 1, false, ErrGuard}, {"held before import", 2, false, ErrGuard},
		{"expired before import", 2, true, ErrAuthority}, {"held before replay", 3, false, ErrGuard},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			check := func(ctx context.Context, d Decision) error {
				calls++
				must(t, original.Authorize(ctx, d))
				if !slices.Equal(d.Transform, want) || d.Common != f.base {
					t.Fatal("satisfied source not protected")
				}
				d.Transform[0] = gitraw.OID{}
				if calls == test.deny {
					return errors.New("synthetic stop")
				}
				return nil
			}
			b := original
			if test.authority {
				b.Authorize = check
			} else {
				b.Guard = check
			}
			_, err := b.Run(t.Context(), Integrate, f.target, f.received, [32]byte{})
			if err != test.want || calls != test.deny {
				t.Fatalf("gate calls=%d, error=%v", calls, err)
			}
			if test.deny < 3 {
				f.untouched(t, index)
			}
			f.clean(t, f.target.Original)
		})
	}
	out := f.run(t, Integrate, [32]byte{}, "replayed")
	if out.Head != out.Incoming || out.Replayed != 1 {
		t.Fatal("satisfied replay made an empty commit")
	}
	f.clean(t, out.Incoming)
}

func TestRecoveryAndDirtyWorkBlockImport(t *testing.T) {
	f := newFixture(t, gitraw.SHA1, false)
	f.change(t, "")
	dir := filepath.Join(f.root, ".git")
	index := read(t, f.root, ".git/index")
	block := func() {
		t.Helper()
		if _, err := f.bridge.Run(t.Context(), Integrate, f.target, f.received, [32]byte{}); err != ErrBlocked {
			t.Fatalf("blocked state: %v", err)
		}
		f.untouched(t, index)
	}
	for _, p := range []string{journal.Path(dir), filepath.Join(dir, "engram", "replay", "transition-v1.json"),
		filepath.Join(dir, "engram", "replay", "state-v1.json"), filepath.Join(dir, "engram", "replay", "terminal-v1.json"),
		filepath.Join(dir, "engram", "replay", "pair-v1.json"),
		filepath.Join(dir, "refs", "heads", "engram-pull", "orphan"),
		rendezvous.WorktreePath(dir), rendezvous.RefPath(dir, f.target.Branch), filepath.Join(dir, "index.lock"),
		filepath.Join(dir, "objects", "info", "alternates")} {
		t.Run(filepath.Base(p), func(t *testing.T) {
			must(t, os.MkdirAll(filepath.Dir(p), 0700))
			must(t, os.WriteFile(p, []byte("interrupted"), 0600))
			block()
			got, err := os.ReadFile(p)
			must(t, err)
			if string(got) != "interrupted" {
				t.Fatal("recovery evidence changed")
			}
			must(t, os.Remove(p))
		})
	}
	must(t, os.Chmod(filepath.Join(f.root, other), 0755))
	block()
	must(t, os.Chmod(filepath.Join(f.root, other), 0644))
	appendText(t, f.root, other, "Draft")
	draft := read(t, f.root, other)
	block()
	localGit(t, f.root, "add", other)
	index = read(t, f.root, ".git/index")
	block()
	if !bytes.Equal(draft, read(t, f.root, other)) {
		t.Fatal("dirty draft lost")
	}
}

func TestUnprovisionedDivergenceStopsBeforeImport(t *testing.T) {
	f := newFixture(t, gitraw.SHA1, false)
	f.change(t, other)
	index := read(t, f.root, ".git/index")
	if _, err := f.bridge.Run(t.Context(), Integrate, f.target, f.received, [32]byte{}); err != ErrBlocked {
		t.Fatalf("unexpected result: %v", err)
	}
	f.untouched(t, index)
}

func TestIncomingProgramsBlockDivergenceBeforeImport(t *testing.T) {
	f := newFixture(t, gitraw.SHA1, true)
	hook := filepath.Join(f.src, ".engram/hooks/prepare-changeset/10-local.sh")
	must(t, os.MkdirAll(filepath.Dir(hook), 0700))
	must(t, os.WriteFile(hook, []byte("#!/usr/bin/env sh\nexit 1\n"), 0755))
	f.change(t, other)
	index := read(t, f.root, ".git/index")
	if _, err := f.bridge.Run(t.Context(), Integrate, f.target, f.received, [32]byte{}); err != ErrBlocked {
		t.Fatalf("unexpected result: %v", err)
	}
	f.untouched(t, index)
}

func TestChangedDraftDuringGuardStopsImport(t *testing.T) {
	f := newFixture(t, gitraw.SHA1, false)
	f.change(t, "")
	index := read(t, f.root, ".git/index")
	calls := 0
	f.bridge.Guard = func(context.Context, Decision) error {
		calls++
		if calls == 2 {
			appendText(t, f.root, other, "Late draft")
		}
		return nil
	}
	if _, err := f.bridge.Run(t.Context(), Integrate, f.target, f.received, [32]byte{}); err != ErrBlocked || calls != 2 {
		t.Fatalf("unexpected result: %v (%d checks)", err, calls)
	}
	if !bytes.Contains(read(t, f.root, other), []byte("Late draft")) {
		t.Fatal("late edit lost")
	}
	f.untouched(t, index)
}
