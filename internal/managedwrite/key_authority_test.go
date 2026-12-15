package managedwrite

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/snapshot"
)

const declarationPath = ".engram/pubkeys/team.pub"

func TestKeyAuthorityIsolatesSnapshotsAndHonorsCancellation(t *testing.T) {
	image := func(data []byte) *checker.Snapshot {
		return &checker.Snapshot{Tree: &snapshot.Tree{Files: map[string]snapshot.File{
			declarationPath: {Path: declarationPath, Role: snapshot.RolePubkey, Data: bytes.Clone(data)},
		}}}
	}
	alice := readFile(t, filepath.Join("..", "snapshot", "testdata", "alice.pub"))
	bob := readFile(t, filepath.Join("..", "snapshot", "testdata", "bob.pub"))
	base, initial, final := image(alice), image(bob), image(bob)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx = WithKeyAuthority(ctx, func(_ context.Context, _, _, _ string, before, after map[string][]byte) error {
		clear(before[declarationPath])
		clear(after[declarationPath])
		cancel()
		return nil
	})
	if err := authorizeKeyChanges(ctx, &gitraw.Repository{}, base, initial, final, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("authorization after cancellation: %v", err)
	}
	if !bytes.Equal(base.Tree.Files[declarationPath].Data, alice) || !bytes.Equal(final.Tree.Files[declarationPath].Data, bob) {
		t.Fatal("callback mutated captured declaration bytes")
	}
}

func expectKeyApproval(t *testing.T, f *managedFixture, wantBefore, wantAfter map[string][]byte) context.Context {
	t.Helper()
	repo, err := gitraw.Discover(t.Context(), f.root)
	if err != nil {
		t.Fatal(err)
	}
	var wantBase string
	if repo.Head != nil {
		wantBase = repo.Head.String()
	}
	calls := 0
	t.Cleanup(func() {
		if calls != 1 {
			t.Errorf("key authority called %d times, want one", calls)
		}
	})
	return WithKeyAuthority(t.Context(), func(ctx context.Context, root, branch, base string, before, after map[string][]byte) error {
		calls++
		if ctx.Err() != nil || root != repo.Root || branch != repo.HeadRef || base != wantBase {
			t.Fatalf("wrong authorization target: %q %q %q", root, branch, base)
		}
		if before == nil || after == nil || !maps.EqualFunc(before, wantBefore, bytes.Equal) || !maps.EqualFunc(after, wantAfter, bytes.Equal) {
			t.Fatal("authority received the wrong paths or bytes")
		}
		// An approving callback cannot alter the accepted or proposed image.
		for _, files := range []map[string][]byte{before, after} {
			for _, data := range files {
				clear(data)
			}
			clear(files)
		}
		return nil
	})
}

func assertKeyRejection(t *testing.T, f *managedFixture, attempt func() (*Result, error)) {
	t.Helper()
	index := filepath.Join(f.gitDir, "index")
	beforeIndex := readFile(t, index)
	beforeObjects := relativeFiles(t, filepath.Join(f.gitDir, "objects"))
	before, err := gitraw.Discover(t.Context(), f.root)
	if err != nil {
		t.Fatal(err)
	}
	result, err := attempt()
	if KindOf(err) != FailureTrust || result == nil || result.Created || result.Commit != nil || result.Validation == nil || result.Validation.HasErrors() {
		t.Fatalf("expected operational trust refusal, got %#v, %v", result, err)
	}
	if strings.Contains(err.Error(), "private provider detail") {
		t.Fatal("private provider diagnostic escaped")
	}
	after, err := gitraw.Discover(t.Context(), f.root)
	if err != nil || !sameRepository(before, after) {
		t.Fatalf("rejection changed the accepted state: %v", err)
	}
	if !slices.Equal(relativeFiles(t, filepath.Join(f.gitDir, "objects")), beforeObjects) {
		t.Fatal("rejection created Git objects")
	}
	assertBytes(t, index, beforeIndex)
	assertNoTransactionArtifacts(t, f.root)
}

func TestKeyAuthorityFirstAdditionDryRunAndDeletion(t *testing.T) {
	f := newManagedFixture(t, gitraw.SHA1, "")
	alice := readFile(t, filepath.Join("..", "snapshot", "testdata", "alice.pub"))
	bob := readFile(t, filepath.Join("..", "snapshot", "testdata", "bob.pub"))
	key := filepath.Join(f.root, filepath.FromSlash(declarationPath))
	writeFile(t, key, alice, 0o644)
	gitRun(t, f.root, "add", declarationPath)
	writeFile(t, key, bob, 0o644) // Unstaged replacement is outside the candidate.
	req := Request{Store: f.root, Message: "Add the first declaration"}
	deny := WithKeyAuthority(t.Context(), func(context.Context, string, string, string, map[string][]byte, map[string][]byte) error {
		return errors.New("private provider detail")
	})
	for _, ctx := range []context.Context{t.Context(), deny} {
		assertKeyRejection(t, f, func() (*Result, error) { return f.engine.Commit(ctx, req) })
	}
	declared := map[string][]byte{declarationPath: alice}
	approval := expectKeyApproval(t, f, nil, declared)
	assertKeyRejection(t, f, func() (*Result, error) { return f.engine.Commit(WithKeyAuthority(approval, nil), req) })
	for _, ctx := range []context.Context{t.Context(), approval} {
		result, err := f.engine.Commit(ctx, Request{Store: f.root, DryRun: true})
		if err != nil || !result.DryRun || result.Created || len(result.Changes) != 1 || result.Changes[0].Path != declarationPath {
			t.Fatalf("dry run = %#v, %v", result, err)
		}
	}
	result, err := f.engine.Commit(approval, req)
	if err != nil || !result.Created {
		t.Fatalf("approved addition = %#v, %v", result, err)
	}
	if got, err := gitCombined(f.root, "show", "HEAD:"+declarationPath); err != nil || !bytes.Equal(got, alice) {
		t.Fatalf("accepted bytes differ from staged declaration: %v", err)
	}
	assertBytes(t, key, bob)

	// A .pub asset and an unchanged accepted declaration need no approval.
	writeFile(t, filepath.Join(f.root, "asset.pub"), []byte("ordinary asset\n"), 0o644)
	gitRun(t, f.root, "add", "asset.pub")
	if result, err := f.engine.Commit(approval, Request{Store: f.root, Message: "Add asset"}); err != nil || !result.Created {
		t.Fatalf("ordinary edit = %#v, %v", result, err)
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	gitRun(t, f.root, "add", "-u")
	req.Message = "Remove the last declaration"
	assertKeyRejection(t, f, func() (*Result, error) { return f.engine.Commit(t.Context(), req) })
	if result, err := f.engine.Commit(expectKeyApproval(t, f, declared, nil), req); err != nil || !result.Created {
		t.Fatalf("approved deletion = %#v, %v", result, err)
	}
}

func TestKeyAuthorityCommitImageInitializationAndReplay(t *testing.T) {
	for _, initialization := range []bool{true, false} {
		name := "replay"
		if initialization {
			name = "initialization"
		}
		t.Run(name, func(t *testing.T) {
			var f *managedFixture
			if initialization {
				f = newUnbornFixture(t, gitraw.SHA1)
			} else {
				f = newManagedFixture(t, gitraw.SHA256, "")
				gitRun(t, f.root, "switch", "-c", "engram-pull/synthetic")
			}
			data := readFile(t, filepath.Join("..", "snapshot", "testdata", "alice.pub"))
			const nested = "topics/.engram/pubkeys/team.pub"
			candidate, modes := candidateFromWorktree(t, f.root, func(root string) {
				writeFile(t, filepath.Join(root, filepath.FromSlash(nested)), data, 0o644)
			})
			req := ImageRequest{Store: f.root, Message: "Accept scoped declaration", Candidate: candidate, Modes: modes, RequireBase: true}
			if !initialization {
				req.RequireClean = true
				req.ExpectedBase = stringPointer(gitOutput(t, f.root, "rev-parse", "HEAD"))
			}
			assertKeyRejection(t, f, func() (*Result, error) { return f.engine.CommitImage(t.Context(), req) })
			ctx := expectKeyApproval(t, f, nil, map[string][]byte{nested: data})
			result, err := f.engine.CommitImage(ctx, req)
			if err != nil || !result.Created || result.Initialization != initialization {
				t.Fatalf("approved image = %#v, %v", result, err)
			}
			assertBytes(t, filepath.Join(f.root, filepath.FromSlash(nested)), data)
			assertNoTransactionArtifacts(t, f.root)
		})
	}
}

func TestKeyAuthorityAliasMoveWithOrdinaryHookOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-hook integration is Unix-specific")
	}
	counter := filepath.Join(t.TempDir(), "runs")
	f := newManagedFixture(t, gitraw.SHA1, countingHook(counter, false))
	data := readFile(t, filepath.Join("..", "snapshot", "testdata", "alice.pub"))
	const oldName = "topics/.engram/pubkeys/old.pub"
	const newName = "topics/.engram/pubkeys/new.pub"
	before := map[string][]byte{declarationPath: data, oldName: data}
	after := map[string][]byte{declarationPath: data, newName: data}
	for name := range before {
		writeFile(t, filepath.Join(f.root, filepath.FromSlash(name)), data, 0o644)
	}
	gitRun(t, f.root, "add", "--all")
	req := Request{Store: f.root, Message: "Approve declarations with a content hook"}
	result, err := f.engine.Commit(expectKeyApproval(t, f, nil, before), req)
	if err != nil || !result.Created {
		t.Fatalf("approved addition = %#v, %v", result, err)
	}
	assertContains(t, filepath.Join(f.root, "topics", "why-files.md"), "Prepared exactly once.")

	// A rename changes the declaration paths even with identical effective
	// sets. Both callback maps must include the unchanged root declaration.
	gitRun(t, f.root, "mv", oldName, newName)
	req.Message = "Rename an alias"
	assertKeyRejection(t, f, func() (*Result, error) { return f.engine.Commit(t.Context(), req) })
	result, err = f.engine.Commit(expectKeyApproval(t, f, before, after), req)
	if err != nil || !result.Created {
		t.Fatalf("approved move = %#v, %v", result, err)
	}
	assertBytes(t, filepath.Join(f.root, filepath.FromSlash(newName)), data)
	assertNoTransactionArtifacts(t, f.root)
}

func TestKeyAuthorityRejectsHookChangesEvenWithApproval(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-hook integration is Unix-specific")
	}
	alice := readFile(t, filepath.Join("..", "snapshot", "testdata", "alice.pub"))
	bob := readFile(t, filepath.Join("..", "snapshot", "testdata", "bob.pub"))
	for _, tc := range []struct {
		name, command    string
		stageKey, dryRun bool
	}{
		{"insert", "mkdir -p .engram/pubkeys && cp source.pub " + declarationPath, false, false},
		{"replace", "cp source.pub " + declarationPath, true, false},
		{"rename", "mv " + declarationPath + " .engram/pubkeys/alias.pub", true, false},
		{"restore base", "rm " + declarationPath + " && rmdir .engram/pubkeys", true, false},
		{"dry run", "cp source.pub " + declarationPath, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newManagedFixture(t, gitraw.SHA1, "#!/usr/bin/env sh\nset -eu\n"+tc.command+"\n")
			key := filepath.Join(f.root, filepath.FromSlash(declarationPath))
			if tc.stageKey {
				writeFile(t, key, alice, 0o644)
			}
			writeFile(t, filepath.Join(f.root, "source.pub"), bob, 0o644)
			gitRun(t, f.root, "add", "--all")
			ctx := WithKeyAuthority(t.Context(), func(context.Context, string, string, string, map[string][]byte, map[string][]byte) error {
				t.Error("attempted to authorize a hook's change to the declared keys")
				return nil
			})
			assertKeyRejection(t, f, func() (*Result, error) {
				return f.engine.Commit(ctx, Request{Store: f.root, Message: "Reject hook changes", DryRun: tc.dryRun})
			})
			if tc.stageKey {
				assertBytes(t, key, alice)
			} else if _, err := os.Lstat(key); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("hook declaration imported: %v", err)
			}
		})
	}
}
