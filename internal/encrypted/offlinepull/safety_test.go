//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package offlinepull

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/advisorylock"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/journal"
	"github.com/ontopix/engram/internal/managedread"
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
	reject(Bridge{Local: f.bridge.Local, Guard: f.bridge.Guard, Final: f.bridge.Final}, f.target, f.received, ErrInvalid)
	reject(Bridge{Local: f.bridge.Local, Authorize: f.bridge.Authorize, Final: f.bridge.Final}, f.target, f.received, ErrInvalid)
	reject(Bridge{Local: f.bridge.Local, Authorize: f.bridge.Authorize, Guard: f.bridge.Guard}, f.target, f.received, ErrInvalid)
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

// Change only the synthetic host clock as the real adapter's last blocking
// recheck completes. Moving Final ahead of recheck must break this test.
type clockAdapter struct {
	Adapter
	now  *int64
	late int64
}

func (a clockAdapter) ApplyLab(ctx context.Context, store *managedread.Store, action string, original managedread.GitState,
	raw *gitraw.Audit, binding, replay [32]byte,
	gate func(gitraw.OID, []gitraw.OID, bool, func() error) error,
) (string, int, []string, [32]byte, error) {
	return a.Adapter.ApplyLab(ctx, store, action, original, raw, binding, replay,
		func(common gitraw.OID, sources []gitraw.OID, importMissing bool, recheck func() error) error {
			return gate(common, sources, importMissing, func() error {
				if err := recheck(); err != nil {
					return err
				}
				if !importMissing {
					*a.now = a.late
				}
				return nil
			})
		})
}

func TestFinalProtectedTimeBeforeDispatch(t *testing.T) {
	const floor, expires int64 = 100, 120
	for _, test := range []struct {
		name, local string
		late        int64
	}{
		{"expired at fast-forward", "", expires},
		{"below protected floor at replay", other, floor - 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t, gitraw.SHA1, test.local != "")
			f.change(t, test.local)
			index := read(t, f.root, ".git/index")
			refs := localGit(t, f.root, "show-ref")
			now := floor
			b := f.bridge
			b.Local = clockAdapter{b.Local, &now, test.late}
			var sources []gitraw.OID
			if test.local != "" {
				sources = []gitraw.OID{f.target.Original}
			}
			b.Authorize = func(ctx context.Context, d Decision) error {
				if now < floor || now >= expires {
					t.Fatal("expected a valid initial sample")
				}
				return f.bridge.Authorize(ctx, d)
			}
			b.Guard = func(ctx context.Context, d Decision) error {
				clear(d.Transform)
				return f.bridge.Guard(ctx, d)
			}
			var samples []int64
			b.Final = func(ctx context.Context, d Decision) error {
				must(t, f.bridge.Final(ctx, d))
				if d.Action != Integrate || d.Replay != [32]byte{} || d.Index != sha256.Sum256(index) ||
					d.Common != f.base || !slices.Equal(d.Transform, sources) {
					t.Fatal("final decision changed")
				}
				samples = append(samples, now)
				if now < floor || now >= expires {
					return errors.New("invalid protected time")
				}
				return nil
			}
			_, err := b.Run(t.Context(), Integrate, f.target, f.received, [32]byte{})
			if err != ErrAuthority || !slices.Equal(samples, []int64{floor, floor, test.late}) {
				t.Fatalf("final samples %v, error %v", samples, err)
			}
			if refs != localGit(t, f.root, "show-ref") || !bytes.Equal(index, read(t, f.root, ".git/index")) {
				t.Fatal("late denial changed refs or index")
			}
			f.clean(t, f.target.Original)
		})
	}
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
		name  string
		deny  int
		check string
		want  error
	}{
		{"held", 1, "guard", ErrGuard}, {"held before import", 2, "guard", ErrGuard},
		{"expired before import", 2, "authorize", ErrAuthority},
		{"final denial before import", 2, "final", ErrAuthority},
		{"held before replay", 3, "guard", ErrGuard},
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
			switch test.check {
			case "authorize":
				b.Authorize = check
			case "guard":
				b.Guard = check
			case "final":
				b.Final = check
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

// A prompt's git status between the capture and the last gate rewrites only
// stat data. The clean integration proceeds. A staged edit still stops it.
func TestIndexRefreshDuringGateDoesNotBlockIntegration(t *testing.T) {
	f := newFixture(t, gitraw.SHA1, false)
	f.change(t, "")
	b, calls := f.bridge, 0
	b.Final = func(context.Context, Decision) error {
		before := read(t, f.root, ".git/index")
		calls++
		when := time.Now().Add(-time.Duration(calls) * time.Hour)
		must(t, os.Chtimes(filepath.Join(f.root, other), when, when))
		localGit(t, f.root, "update-index", "--refresh")
		if bytes.Equal(before, read(t, f.root, ".git/index")) {
			t.Fatal("index was not refreshed")
		}
		return nil
	}
	out, err := b.Run(t.Context(), Integrate, f.target, f.received, [32]byte{})
	if err != nil || out.State != "fast-forwarded" || calls < 2 {
		t.Fatalf("integration = %v, %v after %d gates", out.State, err, calls)
	}
	f.clean(t, f.target.Span.Tip)

	f = newFixture(t, gitraw.SHA1, false)
	f.change(t, "")
	b = f.bridge
	b.Final = func(context.Context, Decision) error {
		appendText(t, f.root, other, "Staged meanwhile")
		localGit(t, f.root, "add", other)
		return nil
	}
	if _, err := b.Run(t.Context(), Integrate, f.target, f.received, [32]byte{}); err != ErrBlocked {
		t.Fatalf("staged edit: %v", err)
	}
}

// A git status holds index.lock for an instant, even with nothing to refresh.
func TestIntegrationWaitsForABriefIndexLock(t *testing.T) {
	f := newFixture(t, gitraw.SHA1, false)
	f.change(t, "")
	lock := filepath.Join(f.root, ".git", "index.lock")
	must(t, os.WriteFile(lock, nil, 0600))
	release := time.AfterFunc(1500*time.Millisecond, func() { os.Remove(lock) })
	defer release.Stop()
	out, err := f.bridge.Run(t.Context(), Integrate, f.target, f.received, [32]byte{})
	if err != nil || out.State != "fast-forwarded" {
		t.Fatalf("integration = %v, %v", out.State, err)
	}
}
