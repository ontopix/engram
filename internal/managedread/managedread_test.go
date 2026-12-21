package managedread

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/changeset"
	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/snapshot"
)

func TestProjectionOwnsOneBatchPerTree(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX shell")
	}
	root := newGitRepository(t, gitraw.SHA1, true)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	// Fail only after Git returned a complete, otherwise valid snapshot.
	script := `#!/bin/sh
dir=${0%/*}
real='` + strings.ReplaceAll(git, "'", "'\\''") + `'
case " $* " in
    *" cat-file --batch "*)
        echo batch >> "$dir/calls"
        "$real" "$@" || exit 1
        if test -f "$dir/late-failure"; then exit 23; fi
        exit 0 ;;
    *) exec "$real" "$@" ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	store := openStore(t, root)
	if _, err := store.Staged(t.Context()); err != nil {
		t.Fatal(err)
	}
	calls, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil || string(calls) != "batch\nbatch\n" {
		t.Fatalf("want independent accepted and staged batches, got %q, %v", calls, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "late-failure"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if view, err := store.Accepted(t.Context()); err == nil || view != nil {
		t.Fatal("returned a snapshot after a failed batch")
	}
}

func TestLogMaximumCountTraversesOnlyAvailableHistory(t *testing.T) {
	root := newGitRepository(t, gitraw.SHA1, true)
	store := openStore(t, root)

	log, err := store.Log(context.Background(), math.MaxInt32)
	if err != nil {
		t.Fatalf("Log: %v", err)
	}
	if len(log.Commits) != 1 {
		t.Fatalf("commits = %d, want 1", len(log.Commits))
	}
}

func TestBaseAbsentProjectsStagedInitialization(t *testing.T) {
	root := newGitRepository(t, gitraw.SHA1, false)
	copyMinimalSnapshot(t, root)
	runGit(t, root, nil, "add", "--all")

	store := openStore(t, root)
	accepted, err := store.Accepted(context.Background())
	if err != nil {
		t.Fatalf("Accepted: %v", err)
	}
	if accepted.State.Ref == nil || *accepted.State.Ref != "refs/heads/main" || accepted.State.Commit != nil || accepted.Snapshot != nil {
		t.Fatalf("unborn accepted view = %#v", accepted)
	}
	staged, err := store.Staged(context.Background())
	if err != nil {
		t.Fatalf("Staged: %v", err)
	}
	if staged.Snapshot == nil || staged.Snapshot.Validation.HasErrors() {
		t.Fatalf("staged validation = %#v", staged.Snapshot)
	}
	for _, entry := range staged.Index {
		if len(entry.Object) != gitraw.SHA1.HexWidth() {
			t.Fatalf("index object width = %d, want %d", len(entry.Object), gitraw.SHA1.HexWidth())
		}
	}

	validation, changes, err := store.CheckStaged(context.Background())
	if err != nil {
		t.Fatalf("CheckStaged: %v", err)
	}
	if validation.Status != checker.StatusComplete || validation.HasErrors() {
		t.Fatalf("CheckStaged validation = %#v", validation)
	}
	if len(changes) == 0 {
		t.Fatal("initialization changes are empty")
	}
	for _, change := range changes {
		if change.Operation != changeset.Added {
			t.Fatalf("initialization change = %#v, want added", change)
		}
	}

	status, err := store.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.Mode != StatusNormal || status.Accepted.Commit != nil || len(status.Staged) != len(changes) || len(status.Unstaged) != 0 {
		t.Fatalf("status = %#v", status)
	}
	diff, err := store.DiffStaged(context.Background())
	if err != nil {
		t.Fatalf("DiffStaged: %v", err)
	}
	if diff.Stat.Added != len(diff.Changes) || diff.Stat.Modified != 0 || diff.Stat.Deleted != 0 {
		t.Fatalf("initial diff stat = %#v", diff.Stat)
	}
	log, err := store.Log(context.Background(), 10)
	if err != nil || len(log.Commits) != 0 {
		t.Fatalf("unborn Log = %#v, %v", log, err)
	}
}

func TestLinkedWorktreeStatusAndDiff(t *testing.T) {
	primary := newGitRepository(t, gitraw.SHA1, true)
	linked := filepath.Join(t.TempDir(), "linked")
	runGit(t, primary, nil, "worktree", "add", "-b", "linked", linked)

	store := openStore(t, linked)
	if store.repository.GitDir == store.repository.CommonGitDir {
		t.Fatalf("linked worktree GitDir = CommonGitDir = %q", store.repository.GitDir)
	}
	modifyFile(t, filepath.Join(linked, "topics", "why-files.md"), "\nStaged sentence.\n")
	runGit(t, linked, nil, "add", "topics/why-files.md")
	modifyFile(t, filepath.Join(linked, "topics", "derived-state.md"), "\nWorking sentence.\n")

	status, err := store.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	wantStaged := []changeset.Change{{Operation: changeset.Modified, Path: "topics/why-files.md"}}
	wantUnstaged := []changeset.Change{{Operation: changeset.Modified, Path: "topics/derived-state.md"}}
	if !reflect.DeepEqual(status.Staged, wantStaged) || !reflect.DeepEqual(status.Unstaged, wantUnstaged) {
		t.Fatalf("status staged/unstaged = %#v / %#v", status.Staged, status.Unstaged)
	}
	if status.Accepted.Ref == nil || *status.Accepted.Ref != "refs/heads/linked" || !reflect.DeepEqual(status.Accepted, status.CandidateBase) {
		t.Fatalf("linked states = accepted %#v, base %#v", status.Accepted, status.CandidateBase)
	}

	stagedDiff, err := store.DiffStaged(context.Background())
	if err != nil {
		t.Fatalf("DiffStaged: %v", err)
	}
	if !reflect.DeepEqual(stagedDiff.Changes, wantStaged) || stagedDiff.Stat.Modified != 1 {
		t.Fatalf("staged diff = %#v", stagedDiff)
	}
	workingDiff, err := store.DiffWorking(context.Background())
	if err != nil {
		t.Fatalf("DiffWorking: %v", err)
	}
	if !reflect.DeepEqual(workingDiff.Changes, wantUnstaged) || workingDiff.Stat.Modified != 1 {
		t.Fatalf("working diff = %#v", workingDiff)
	}
}

func TestConflictedAndIntentToAddIndexRejected(t *testing.T) {
	t.Run("conflicted stages", func(t *testing.T) {
		root := newGitRepository(t, gitraw.SHA1, true)
		runGit(t, root, nil, "checkout", "-b", "side")
		replaceOnce(t, filepath.Join(root, "topics", "why-files.md"), "# Why files", "# Side version")
		commitAll(t, root, "side")
		runGit(t, root, nil, "checkout", "main")
		replaceOnce(t, filepath.Join(root, "topics", "why-files.md"), "# Why files", "# Main version")
		commitAll(t, root, "main")
		result := runGitStatus(t, root, nil, "merge", "side")
		if result == 0 {
			t.Fatal("merge unexpectedly succeeded without conflict")
		}

		store := openStore(t, root)
		_, err := store.Staged(context.Background())
		assertIndexError(t, err, IndexConflict, "topics/why-files.md")
		if _, err := store.Status(context.Background()); err == nil {
			t.Fatal("Status succeeded with conflicted index")
		}
		if _, err := store.DiffStaged(context.Background()); err == nil {
			t.Fatal("DiffStaged succeeded with conflicted index")
		}
	})

	t.Run("intent to add", func(t *testing.T) {
		root := newGitRepository(t, gitraw.SHA1, true)
		writeFile(t, filepath.Join(root, "draft.bin"), []byte("draft\n"), 0o644)
		runGit(t, root, nil, "add", "--intent-to-add", "draft.bin")
		store := openStore(t, root)
		_, err := store.Staged(context.Background())
		assertIndexError(t, err, IndexConflict, "draft.bin")
	})
}

func TestMalformedIndexIsRejectedAsTypedInputFailure(t *testing.T) {
	for _, operation := range []struct {
		name string
		run  func(context.Context, *Store) error
	}{
		{name: "staged", run: func(ctx context.Context, store *Store) error { _, err := store.Staged(ctx); return err }},
		{name: "status", run: func(ctx context.Context, store *Store) error { _, err := store.Status(ctx); return err }},
		{name: "diff", run: func(ctx context.Context, store *Store) error { _, err := store.DiffStaged(ctx); return err }},
	} {
		t.Run(operation.name, func(t *testing.T) {
			root := newGitRepository(t, gitraw.SHA1, true)
			store := openStore(t, root)
			if err := os.WriteFile(filepath.Join(store.repository.GitDir, "index"), []byte("not a Git index\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			err := operation.run(context.Background(), store)
			var indexError *IndexError
			if !errors.As(err, &indexError) || indexError.Kind != IndexMalformed {
				t.Fatalf("error = %T %v, want malformed IndexError", err, err)
			}
		})
	}
}

func TestCandidateModeRules(t *testing.T) {
	t.Run("new executable", func(t *testing.T) {
		root := newGitRepository(t, gitraw.SHA1, true)
		writeFile(t, filepath.Join(root, "asset.bin"), []byte("asset\n"), 0o755)
		runGit(t, root, nil, "add", "asset.bin")
		runGit(t, root, nil, "update-index", "--chmod=+x", "asset.bin")
		store := openStore(t, root)
		_, err := store.Staged(context.Background())
		assertIndexError(t, err, IndexMode, "asset.bin")
	})

	t.Run("surviving mode changes", func(t *testing.T) {
		root := newGitRepository(t, gitraw.SHA1, true)
		runGit(t, root, nil, "update-index", "--chmod=+x", "topics/why-files.md")
		store := openStore(t, root)
		_, err := store.Staged(context.Background())
		assertIndexError(t, err, IndexMode, "topics/why-files.md")
	})

	t.Run("surviving configuration executable", func(t *testing.T) {
		root := newGitRepository(t, gitraw.SHA1, true)
		runGit(t, root, nil, "update-index", "--chmod=+x", ".engram/root.yaml")
		runGit(t, root, nil, "commit", "--no-gpg-sign", "-m", "preserve configuration mode")

		staged, err := openStore(t, root).Staged(context.Background())
		if err != nil {
			t.Fatalf("Staged with preserved configuration mode: %v", err)
		}
		if staged.Modes[".engram/root.yaml"] != gitraw.ModeExecutable {
			t.Fatalf("configuration mode = %q, want %q", staged.Modes[".engram/root.yaml"], gitraw.ModeExecutable)
		}
	})
}

func TestDiffRejectsPrunedIndexEntry(t *testing.T) {
	root := newGitRepository(t, gitraw.SHA1, true)
	writeFile(t, filepath.Join(root, ".hidden"), []byte("not logical\n"), 0o644)
	runGit(t, root, nil, "add", "-f", ".hidden")

	store := openStore(t, root)
	_, err := store.Staged(context.Background())
	assertIndexError(t, err, IndexConflict, ".hidden")
}

func TestStagedFromAlternateIndexDoesNotUseLiveIndex(t *testing.T) {
	root := newGitRepository(t, gitraw.SHA1, true)
	store := openStore(t, root)
	liveIndex := filepath.Join(store.repository.GitDir, "index")
	data, err := os.ReadFile(liveIndex)
	if err != nil {
		t.Fatal(err)
	}
	alternate := filepath.Join(t.TempDir(), "prospective.index")
	writeFile(t, alternate, data, 0o600)

	modifyFile(t, filepath.Join(root, "topics", "why-files.md"), "\nProspective edit.\n")
	runGit(t, root, []string{"GIT_INDEX_FILE=" + alternate}, "add", "topics/why-files.md")

	projected, err := store.StagedFromIndex(context.Background(), alternate)
	if err != nil {
		t.Fatalf("StagedFromIndex: %v", err)
	}
	accepted, err := store.Accepted(context.Background())
	if err != nil {
		t.Fatalf("Accepted: %v", err)
	}
	want := []changeset.Change{{Operation: changeset.Modified, Path: "topics/why-files.md"}}
	if got := changeset.Diff(snapshotTree(accepted), snapshotTree(projected)); !reflect.DeepEqual(got, want) {
		t.Fatalf("alternate index changes = %#v, want %#v", got, want)
	}
	live, err := store.DiffStaged(context.Background())
	if err != nil || len(live.Changes) != 0 {
		t.Fatalf("live index changed: diff %#v, error %v", live, err)
	}
}

func TestInvalidAcceptedHistoryAggregatesCheckerResults(t *testing.T) {
	root := newGitRepository(t, gitraw.SHA1, true)
	rootID := strings.TrimSpace(runGit(t, root, nil, "rev-parse", "HEAD"))
	if err := os.Remove(filepath.Join(root, ".engram", "root.yaml")); err != nil {
		t.Fatal(err)
	}
	commitAll(t, root, "invalid snapshot")
	tipID := strings.TrimSpace(runGit(t, root, nil, "rev-parse", "HEAD"))

	store := openStore(t, root)
	state, err := store.CheckAcceptedState(context.Background())
	if err != nil {
		t.Fatalf("CheckAcceptedState: %v", err)
	}
	if state.Target != checker.TargetManagedState || state.Status != checker.StatusComplete || !hasFinding(state.Findings, "E105", ".engram/root.yaml") {
		t.Fatalf("managed state validation = %#v", state)
	}
	audit, err := store.AuditAccepted(context.Background())
	if err != nil {
		t.Fatalf("AuditAccepted: %v", err)
	}
	if audit.Tip != tipID || audit.Validation.Target != checker.TargetManagedStore || audit.Validation.Status != checker.StatusComplete || !audit.Validation.HasErrors() {
		t.Fatalf("managed validation = %#v", audit.Validation)
	}
	if !hasFinding(audit.Validation.Findings, "E105", ".engram/root.yaml") {
		t.Fatalf("managed findings = %#v, want E105", audit.Validation.Findings)
	}
	if len(audit.Audits) != 2 || audit.Audits[0].Base != nil || audit.Audits[0].Candidate != rootID || audit.Audits[1].Base == nil || *audit.Audits[1].Base != rootID || audit.Audits[1].Candidate != tipID {
		t.Fatalf("history audits = %#v", audit.Audits)
	}

	log, err := store.Log(context.Background(), 10)
	if err != nil {
		t.Fatalf("Log: %v", err)
	}
	if len(log.Commits) != 2 || log.Commits[0].ID != tipID || log.Commits[1].ID != rootID || log.Commits[0].Message != "invalid snapshot\n" {
		t.Fatalf("log = %#v", log)
	}
	if log.Commits[0].Author == nil || log.Commits[0].Author.Name != "Ada" || log.Commits[0].CommittedAt == nil {
		t.Fatalf("decoded commit metadata = %#v", log.Commits[0])
	}

	revision, err := store.ResolveRevision(context.Background(), rootID)
	if err != nil || revision.Value == nil || *revision.Value != rootID {
		t.Fatalf("ResolveRevision = %#v, %v", revision, err)
	}
	diff, err := store.Diff(context.Background(), RevisionSelector(rootID), RevisionSelector(tipID))
	if err != nil {
		t.Fatalf("revision Diff: %v", err)
	}
	want := []changeset.Change{{Operation: changeset.Deleted, Path: ".engram/root.yaml"}}
	if !reflect.DeepEqual(diff.Changes, want) || diff.Stat.Deleted != 1 {
		t.Fatalf("revision diff = %#v", diff)
	}
	if _, err := store.ResolveRevision(context.Background(), rootID[:12]); err == nil {
		t.Fatal("abbreviated revision accepted")
	}
}

func TestAcceptedProjectionIncludesHierarchicalHooks(t *testing.T) {
	root := newGitRepository(t, gitraw.SHA1, true)
	hook := filepath.Join(root, "topics", ".engram", "hooks", "prepare-changeset", "10-local.sh")
	writeFile(t, hook, []byte("#!/usr/bin/env sh\nexit 0\n"), 0o644)
	commitAll(t, root, "add hierarchical hook")

	audit, err := openStore(t, root).AuditAccepted(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if audit.Validation.Status != checker.StatusComplete || audit.Validation.HasErrors() {
		t.Fatalf("managed validation = %#v", audit.Validation)
	}
	tip := audit.Snapshots[audit.Tip]
	logicalPath := "topics/.engram/hooks/prepare-changeset/10-local.sh"
	if tip == nil || tip.Tree.Files[logicalPath].Role != snapshot.RoleHook {
		t.Fatalf("hierarchical hook was not projected: %#v", tip)
	}
}

func TestRevisionDiffDoesNotReadHistoryOlderThanSelectedEndpoint(t *testing.T) {
	root := newGitRepository(t, gitraw.SHA1, true)
	oldest := strings.TrimSpace(runGit(t, root, nil, "rev-parse", "HEAD"))
	modifyFile(t, filepath.Join(root, "topics", "why-files.md"), "\nMiddle revision.\n")
	commitAll(t, root, "middle")
	middle := strings.TrimSpace(runGit(t, root, nil, "rev-parse", "HEAD"))
	modifyFile(t, filepath.Join(root, "topics", "why-files.md"), "\nTip revision.\n")
	commitAll(t, root, "tip")
	tip := strings.TrimSpace(runGit(t, root, nil, "rev-parse", "HEAD"))

	oldestObject := filepath.Join(root, ".git", "objects", oldest[:2], oldest[2:])
	if err := os.Remove(oldestObject); err != nil {
		t.Fatalf("remove older commit object: %v", err)
	}

	diff, err := openStore(t, root).Diff(context.Background(), RevisionSelector(middle), RevisionSelector(tip))
	if err != nil {
		t.Fatalf("bounded revision diff: %v", err)
	}
	if len(diff.Changes) != 1 || diff.Changes[0].Path != "topics/why-files.md" || diff.Changes[0].Operation != changeset.Modified {
		t.Fatalf("diff = %#v", diff)
	}
}

const routineTestDirectory = "topics/.engram/routines/daily-journal"

// writeRoutineDirectory adds one routine with a support document, a binary
// asset, and a program to the minimal snapshot, and lists it in the map of
// `topics/`.
func writeRoutineDirectory(t *testing.T, root string) (binary []byte) {
	t.Helper()
	directory := filepath.Join(root, filepath.FromSlash(routineTestDirectory))
	writeFile(t, filepath.Join(directory, "ROUTINE.md"), []byte("---\nengram: routine/v2\nname: daily-journal\ndescription: Proposes a grounded journal update.\ncron: \"17 2 * * *\"\n---\n\n# Daily journal\n\nFollow [the coverage rules](references/coverage.md) and run [the collector](scripts/collect.sh).\n"), 0o644)
	writeFile(t, filepath.Join(directory, "references", "coverage.md"), []byte("# Coverage\n\nSee [[topics/why-files]] and [the declaration](../ROUTINE.md).\n"), 0o644)
	binary = []byte{0xff, 0xfe, 0x00, '\r', '\n', 0x80}
	writeFile(t, filepath.Join(directory, "assets", "data.bin"), binary, 0o644)
	writeFile(t, filepath.Join(directory, "scripts", "collect.sh"), []byte("#!/bin/sh\necho collect\n"), 0o644)
	modifyFile(t, filepath.Join(root, "topics", "README.md"),
		"\n<!-- engram:routines -->\n- daily-journal — `17 2 * * *` UTC — Proposes a grounded journal update.\n<!-- /engram:routines -->\n")
	return binary
}

func assertRoutineProjection(t *testing.T, projected *checker.Snapshot, binary []byte) {
	t.Helper()
	if projected == nil || projected.Tree == nil {
		t.Fatal("routine snapshot is not projected")
	}
	for name, role := range map[string]snapshot.FileRole{
		routineTestDirectory + "/ROUTINE.md":             snapshot.RoleRoutine,
		routineTestDirectory + "/references/coverage.md": snapshot.RoleRoutineMarkdown,
		routineTestDirectory + "/assets/data.bin":        snapshot.RoleRoutineSupport,
		routineTestDirectory + "/scripts/collect.sh":     snapshot.RoleRoutineSupport,
	} {
		if file, exists := projected.Tree.Files[name]; !exists || file.Role != role {
			t.Fatalf("%s = role %d, exists %t; want role %d", name, file.Role, exists, role)
		}
	}
	if got := projected.Tree.Files[routineTestDirectory+"/assets/data.bin"].Data; !bytes.Equal(got, binary) {
		t.Fatalf("binary support file = %x, want %x", got, binary)
	}
	listable, unlistable := projected.ListRoutines()
	if len(listable) != 1 || listable[0].Path != routineTestDirectory || listable[0].Cron != "17 2 * * *" || len(unlistable) != 0 {
		t.Fatalf("routines = %#v, unlistable = %q", listable, unlistable)
	}
}

func TestRoutineDirectoriesProjectThroughManagedStates(t *testing.T) {
	root := newGitRepository(t, gitraw.SHA1, true)
	binary := writeRoutineDirectory(t, root)
	runGit(t, root, nil, "add", "--all")

	store := openStore(t, root)
	staged, err := store.Staged(context.Background())
	if err != nil {
		t.Fatalf("Staged: %v", err)
	}
	if staged.Snapshot == nil || len(staged.Snapshot.Validation.Findings) != 0 {
		t.Fatalf("staged routine projection = %#v", staged.Snapshot)
	}
	assertRoutineProjection(t, staged.Snapshot, binary)
	if validation, _, err := store.CheckStaged(context.Background()); err != nil || validation.Status != checker.StatusComplete || validation.HasErrors() {
		t.Fatalf("CheckStaged = %#v, %v", validation, err)
	}

	commitAll(t, root, "add routine directory")
	audit, err := openStore(t, root).AuditAccepted(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if audit.Validation.Status != checker.StatusComplete || audit.Validation.HasErrors() {
		t.Fatalf("managed validation = %#v", audit.Validation)
	}
	assertRoutineProjection(t, audit.Snapshots[audit.Tip], binary)
}

// An accepted support program may be executable. Both regular-file modes are
// read from accepted history, and a surviving file keeps its accepted mode;
// like a hook program, a newly staged file must be 100644.
func TestRoutineSupportProgramModes(t *testing.T) {
	const program = routineTestDirectory + "/scripts/collect.sh"
	root := newGitRepository(t, gitraw.SHA1, true)
	binary := writeRoutineDirectory(t, root)
	commitAll(t, root, "add routine directory")
	if err := os.Chmod(filepath.Join(root, filepath.FromSlash(program)), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, nil, "update-index", "--chmod=+x", program)
	runGit(t, root, nil, "commit", "--no-gpg-sign", "-m", "make the collector executable")

	audit, err := openStore(t, root).AuditAccepted(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if audit.Validation.Status != checker.StatusComplete || audit.Validation.HasErrors() {
		t.Fatalf("managed validation = %#v", audit.Validation)
	}
	assertRoutineProjection(t, audit.Snapshots[audit.Tip], binary)

	modifyFile(t, filepath.Join(root, filepath.FromSlash(program)), "echo more\n")
	runGit(t, root, nil, "add", program)
	runGit(t, root, nil, "update-index", "--chmod=+x", program)
	staged, err := openStore(t, root).Staged(context.Background())
	if err != nil {
		t.Fatalf("Staged with a surviving executable support file: %v", err)
	}
	if staged.Modes[program] != gitraw.ModeExecutable || staged.Snapshot.Validation.HasErrors() {
		t.Fatalf("mode = %q, validation = %#v", staged.Modes[program], staged.Snapshot.Validation)
	}
	if got := string(staged.Snapshot.Tree.Files[program].Data); got != "#!/bin/sh\necho collect\necho more\n" {
		t.Fatalf("staged program = %q", got)
	}

	added := routineTestDirectory + "/scripts/new.sh"
	writeFile(t, filepath.Join(root, filepath.FromSlash(added)), []byte("#!/bin/sh\n"), 0o755)
	runGit(t, root, nil, "add", added)
	runGit(t, root, nil, "update-index", "--chmod=+x", added)
	_, err = openStore(t, root).Staged(context.Background())
	assertIndexError(t, err, IndexMode, added)
}

func TestRoutineDirectoriesRejectLinksInManagedStates(t *testing.T) {
	root := newGitRepository(t, gitraw.SHA1, true)
	writeRoutineDirectory(t, root)
	commitAll(t, root, "add routine directory")

	link := filepath.Join(root, filepath.FromSlash(routineTestDirectory), "scripts", "link.sh")
	if err := os.Symlink("collect.sh", link); err != nil {
		t.Skipf("symbolic links are unavailable: %v", err)
	}
	runGit(t, root, nil, "add", routineTestDirectory+"/scripts/link.sh")
	tip := strings.TrimSpace(runGit(t, root, nil, "rev-parse", "HEAD"))
	runGit(t, root, nil, "update-index", "--add", "--cacheinfo", "160000,"+tip+","+routineTestDirectory+"/vendor")

	store := openStore(t, root)
	staged, err := store.Staged(context.Background())
	if err != nil {
		t.Fatalf("Staged: %v", err)
	}
	// The gitlink is reported at its containing directory and the symbolic
	// link at its own path, as core §2.4 orders them. The routine is then not
	// listable, so the region its map still carries is reported too.
	findings := staged.Snapshot.Validation.Findings
	wantFindings := []checker.Finding{
		{Code: "E309", Path: routineTestDirectory},
		{Code: "E103", Path: routineTestDirectory + "/scripts/link.sh"},
		{Code: "E406", Path: "topics/README.md"},
	}
	if len(findings) != len(wantFindings) {
		t.Fatalf("staged findings = %#v", findings)
	}
	for index, want := range wantFindings {
		if findings[index].Code != want.Code || findings[index].Path != want.Path {
			t.Fatalf("staged finding %d = %#v, want %s at %s", index, findings[index], want.Code, want.Path)
		}
	}
	if _, exists := staged.Snapshot.Tree.Files[routineTestDirectory+"/scripts/link.sh"]; exists {
		t.Fatal("symbolic link was projected as a routine file")
	}
	if listable, unlistable := staged.Snapshot.ListRoutines(); len(listable) != 0 || len(unlistable) != 1 {
		t.Fatalf("routines = %#v, unlistable = %q", listable, unlistable)
	}

	// The same entries in accepted history are reported by the audit rather
	// than read through.
	runGit(t, root, nil, "commit", "--no-gpg-sign", "-m", "add links")
	audit, err := openStore(t, root).AuditAccepted(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !hasFinding(audit.Validation.Findings, "E309", routineTestDirectory) || !hasFinding(audit.Validation.Findings, "E103", routineTestDirectory+"/scripts/link.sh") {
		t.Fatalf("audit findings = %#v", audit.Validation.Findings)
	}
	if hasFinding(audit.Validation.Findings, "E603", ".") || hasFinding(audit.Validation.Findings, "E309", routineTestDirectory+"/scripts") {
		t.Fatalf("audit findings = %#v", audit.Validation.Findings)
	}
}

// An empty support directory can only reach accepted history as an entry
// that names the empty tree. It is still a traversed directory there.
// A retired declaration is an ordinary opaque file of the logical tree in
// every managed state: accepted history that holds one stays conforming, its
// exact bytes are projected without being decoded, and one changeset replaces
// it by a routine directory.
func TestRetiredRoutineDeclarationInManagedStates(t *testing.T) {
	const retired = "topics/.engram/routines/daily-journal.md"
	root := newGitRepository(t, gitraw.SHA1, true)
	undecodable := []byte{0xff, 0xfe, 0x00, '\r', '\n'}
	writeFile(t, filepath.Join(root, filepath.FromSlash(retired)), undecodable, 0o644)
	commitAll(t, root, "add a single-file routine")
	modifyFile(t, filepath.Join(root, "topics", "why-files.md"), "\nA later revision.\n")
	commitAll(t, root, "later revision")

	audit, err := openStore(t, root).AuditAccepted(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if audit.Validation.Status != checker.StatusComplete || audit.Validation.HasErrors() {
		t.Fatalf("managed validation = %#v", audit.Validation)
	}
	if len(audit.Validation.Findings) != 1 || !hasFinding(audit.Validation.Findings, "W905", retired) {
		t.Fatalf("audit findings = %#v, want only W905 at %s", audit.Validation.Findings, retired)
	}
	holding := 0
	for _, accepted := range audit.Snapshots {
		file, exists := accepted.Tree.Files[retired]
		if !exists {
			continue
		}
		holding++
		if file.Role != snapshot.RoleRetiredRoutine || !bytes.Equal(file.Data, undecodable) {
			t.Fatalf("accepted retired declaration = %#v", file)
		}
		if listable, unlistable := accepted.ListRoutines(); len(listable)+len(unlistable) != 0 {
			t.Fatalf("routines = %#v, %q; a retired declaration is not a routine", listable, unlistable)
		}
	}
	if holding != 2 {
		t.Fatalf("%d accepted snapshots hold the retired declaration, want 2", holding)
	}

	// The conversion is an ordinary changeset: the file is removed and the
	// routine directory and its listing are added.
	runGit(t, root, nil, "rm", "--quiet", retired)
	binary := writeRoutineDirectory(t, root)
	runGit(t, root, nil, "add", "--all")
	store := openStore(t, root)
	staged, err := store.Staged(context.Background())
	if err != nil {
		t.Fatalf("Staged: %v", err)
	}
	if staged.Snapshot == nil || len(staged.Snapshot.Validation.Findings) != 0 {
		t.Fatalf("staged conversion = %#v", staged.Snapshot)
	}
	if _, exists := staged.Snapshot.Tree.Files[retired]; exists {
		t.Fatal("the removed retired declaration is still projected")
	}
	assertRoutineProjection(t, staged.Snapshot, binary)
	if validation, _, err := store.CheckStaged(context.Background()); err != nil || validation.Status != checker.StatusComplete || len(validation.Findings) != 0 {
		t.Fatalf("CheckStaged = %#v, %v", validation, err)
	}

	commitAll(t, root, "convert to a routine directory")
	audit, err = openStore(t, root).AuditAccepted(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if audit.Validation.Status != checker.StatusComplete || audit.Validation.HasErrors() {
		t.Fatalf("managed validation after conversion = %#v", audit.Validation)
	}
	assertRoutineProjection(t, audit.Snapshots[audit.Tip], binary)
	if retiredNow := audit.Snapshots[audit.Tip].ListRetiredRoutines(); len(retiredNow) != 0 {
		t.Fatalf("retired after conversion = %q", retiredNow)
	}
}

func TestMemorySourceKeepsEmptyRoutineSupportDirectory(t *testing.T) {
	tree := &snapshot.Tree{
		Directories: []string{"."},
		Files: map[string]snapshot.File{
			".engram/routines/sweep/ROUTINE.md": {Path: ".engram/routines/sweep/ROUTINE.md", Role: snapshot.RoleRoutine, Data: []byte("routine\n")},
		},
		Boundaries: map[string]snapshot.Kind{
			".engram":                           snapshot.KindDirectory,
			".engram/routines":                  snapshot.KindDirectory,
			".engram/routines/sweep":            snapshot.KindDirectory,
			".engram/routines/sweep/ROUTINE.md": snapshot.KindRegular,
			".engram/routines/sweep/empty":      snapshot.KindDirectory,
		},
	}
	projected, err := snapshot.Load(newMemorySource(tree))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []string{".engram/routines/sweep", ".engram/routines/sweep/empty"}
	if len(projected.Routines) != 1 || !reflect.DeepEqual(projected.Routines[0].Directories, want) || !projected.Routines[0].LayoutValid {
		t.Fatalf("routines = %#v", projected.Routines)
	}
}

func TestSHA256IndexObjectWidth(t *testing.T) {
	root, ok := tryNewSHA256Repository(t)
	if !ok {
		t.Skip("Git does not support SHA-256 repositories")
	}
	copyMinimalSnapshot(t, root)
	commitAll(t, root, "root")
	modifyFile(t, filepath.Join(root, "topics", "why-files.md"), "\nSHA-256 edit.\n")
	runGit(t, root, nil, "add", "topics/why-files.md")

	store := openStore(t, root)
	if store.repository.Format != gitraw.SHA256 {
		t.Fatalf("object format = %q", store.repository.Format)
	}
	staged, err := store.Staged(context.Background())
	if err != nil {
		t.Fatalf("Staged: %v", err)
	}
	for _, entry := range staged.Index {
		if len(entry.Object) != gitraw.SHA256.HexWidth() {
			t.Fatalf("SHA-256 object %q has width %d", entry.Object, len(entry.Object))
		}
	}
	diff, err := store.DiffStaged(context.Background())
	if err != nil || diff.Stat.Modified != 1 {
		t.Fatalf("SHA-256 diff = %#v, %v", diff, err)
	}
}

func TestOpenRequiresExactWorktreeRoot(t *testing.T) {
	root := newGitRepository(t, gitraw.SHA1, true)
	_, err := Open(context.Background(), filepath.Join(root, "topics"))
	if !errors.Is(err, gitraw.ErrRepository) {
		t.Fatalf("Open(subdirectory) error = %T %v, want repository", err, err)
	}
}

func TestManagedOperationsRejectAcceptedRefChangeAfterCapture(t *testing.T) {
	operations := []struct {
		name string
		run  func(context.Context, *Store) error
	}{
		{name: operationStatus, run: func(ctx context.Context, store *Store) error {
			_, err := store.Status(ctx)
			return err
		}},
		{name: operationDiff, run: func(ctx context.Context, store *Store) error {
			_, err := store.DiffWorking(ctx)
			return err
		}},
		{name: operationCheckAcceptedState, run: func(ctx context.Context, store *Store) error {
			_, err := store.CheckAcceptedState(ctx)
			return err
		}},
		{name: operationCheckStaged, run: func(ctx context.Context, store *Store) error {
			_, _, err := store.CheckStaged(ctx)
			return err
		}},
		{name: operationAudit, run: func(ctx context.Context, store *Store) error {
			_, err := store.AuditAccepted(ctx)
			return err
		}},
	}
	for _, operation := range operations {
		t.Run(operation.name, func(t *testing.T) {
			root := newGitRepository(t, gitraw.SHA1, true)
			oldID := strings.TrimSpace(runGit(t, root, nil, "rev-parse", "HEAD"))
			treeID := strings.TrimSpace(runGit(t, root, nil, "rev-parse", "HEAD^{tree}"))
			newID := strings.TrimSpace(runGit(t, root, nil, "commit-tree", treeID, "-p", oldID, "-m", "concurrent ref move"))
			store := openStore(t, root)
			fired := false
			store.afterCapture = func(got string) {
				if fired || got != operation.name {
					return
				}
				fired = true
				runGit(t, root, nil, "update-ref", "refs/heads/main", newID, oldID)
			}

			err := operation.run(context.Background(), store)
			assertConcurrencyError(t, err, "HEAD/ref")
			if !fired {
				t.Fatal("capture fault seam did not run")
			}
		})
	}
}

func TestStatusRejectsSymbolicHeadChangeAtSameCommit(t *testing.T) {
	root := newGitRepository(t, gitraw.SHA1, true)
	runGit(t, root, nil, "branch", "other", "HEAD")
	store := openStore(t, root)
	store.afterCapture = func(operation string) {
		if operation == operationStatus {
			runGit(t, root, nil, "symbolic-ref", "HEAD", "refs/heads/other")
		}
	}
	_, err := store.Status(context.Background())
	assertConcurrencyError(t, err, "HEAD/ref")
}

func TestStatusAndAuditStartFromFreshAcceptedTip(t *testing.T) {
	root := newGitRepository(t, gitraw.SHA1, true)
	store := openStore(t, root)
	modifyFile(t, filepath.Join(root, "topics", "why-files.md"), "\nCommitted after opening the handle.\n")
	commitAll(t, root, "new accepted tip")
	tip := strings.TrimSpace(runGit(t, root, nil, "rev-parse", "HEAD"))

	status, err := store.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.Accepted.Commit == nil || *status.Accepted.Commit != tip || len(status.Staged) != 0 || len(status.Unstaged) != 0 {
		t.Fatalf("fresh status = %#v", status)
	}
	audit, err := store.AuditAccepted(context.Background())
	if err != nil {
		t.Fatalf("AuditAccepted: %v", err)
	}
	if audit.Tip != tip {
		t.Fatalf("fresh audit tip = %q, want %q", audit.Tip, tip)
	}
}

func TestAuditAcceptedIncludesAndReobservesPresentationE601(t *testing.T) {
	t.Run("finding", func(t *testing.T) {
		root := newGitRepository(t, gitraw.SHA1, true)
		runGit(t, root, nil, "config", "core.autocrlf", "true")
		audit, err := openStore(t, root).AuditAccepted(context.Background())
		if err != nil {
			t.Fatalf("AuditAccepted: %v", err)
		}
		if !hasFinding(audit.Validation.Findings, "E601", ".") {
			t.Fatalf("managed findings = %#v, want presentation E601", audit.Validation.Findings)
		}
	})

	t.Run("concurrent presentation", func(t *testing.T) {
		root := newGitRepository(t, gitraw.SHA1, true)
		store := openStore(t, root)
		store.afterCapture = func(operation string) {
			if operation == operationAudit {
				runGit(t, root, nil, "config", "core.autocrlf", "true")
			}
		}
		_, err := store.AuditAccepted(context.Background())
		assertConcurrencyError(t, err, "presentation")
	})
}

func TestStatusReobservesIndexAndWorkingInputs(t *testing.T) {
	t.Run("index", func(t *testing.T) {
		root := newGitRepository(t, gitraw.SHA1, true)
		store := openStore(t, root)
		store.afterCapture = func(operation string) {
			if operation == operationStatus {
				runGit(t, root, nil, "update-index", "--chmod=+x", "topics/why-files.md")
			}
		}
		_, err := store.Status(context.Background())
		assertConcurrencyError(t, err, "index")
	})

	t.Run("working", func(t *testing.T) {
		root := newGitRepository(t, gitraw.SHA1, true)
		store := openStore(t, root)
		store.afterCapture = func(operation string) {
			if operation == operationStatus {
				modifyFile(t, filepath.Join(root, "topics", "why-files.md"), "\nConcurrent working edit.\n")
			}
		}
		_, err := store.Status(context.Background())
		assertConcurrencyError(t, err, "working")
	})
}

func TestManagedOperationsIgnoreInputsOutsideTheirScope(t *testing.T) {
	t.Run("check staged ignores working", func(t *testing.T) {
		root := newGitRepository(t, gitraw.SHA1, true)
		store := openStore(t, root)
		store.afterCapture = func(operation string) {
			if operation == operationCheckStaged {
				modifyFile(t, filepath.Join(root, "topics", "why-files.md"), "\nUnstaged after capture.\n")
			}
		}
		validation, _, err := store.CheckStaged(context.Background())
		if err != nil || validation.Status != checker.StatusComplete {
			t.Fatalf("CheckStaged = %#v, %v", validation, err)
		}
	})

	t.Run("revision diff ignores index and working", func(t *testing.T) {
		root := newGitRepository(t, gitraw.SHA1, true)
		head := strings.TrimSpace(runGit(t, root, nil, "rev-parse", "HEAD"))
		store := openStore(t, root)
		store.afterCapture = func(operation string) {
			if operation != operationDiff {
				return
			}
			modifyFile(t, filepath.Join(root, "topics", "why-files.md"), "\nDraft outside revision diff.\n")
			runGit(t, root, nil, "add", "topics/why-files.md")
		}
		diff, err := store.Diff(context.Background(), RevisionSelector(head), RevisionSelector(head))
		if err != nil || len(diff.Changes) != 0 {
			t.Fatalf("revision diff = %#v, %v", diff, err)
		}
	})
}

func assertConcurrencyError(t *testing.T, err error, input string) {
	t.Helper()
	var concurrent *ConcurrencyError
	if !errors.Is(err, ErrConcurrent) || !errors.As(err, &concurrent) {
		t.Fatalf("error = %T %v, want managed concurrency error", err, err)
	}
	if !contains(concurrent.Inputs, input) {
		t.Fatalf("concurrency inputs = %#v, want %q", concurrent.Inputs, input)
	}
}

func assertIndexError(t *testing.T, err error, kind IndexFailure, path string) {
	t.Helper()
	var indexError *IndexError
	if !errors.As(err, &indexError) {
		t.Fatalf("error = %T %v, want *IndexError", err, err)
	}
	if indexError.Kind != kind || !contains(indexError.Paths, path) {
		t.Fatalf("index error = %#v, want kind %q path %q", indexError, kind, path)
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func hasFinding(findings []checker.Finding, code, path string) bool {
	for _, finding := range findings {
		if finding.Code == code && finding.Path == path {
			return true
		}
	}
	return false
}

func openStore(t *testing.T, root string) *Store {
	t.Helper()
	store, err := Open(context.Background(), root)
	if err != nil {
		t.Fatalf("Open(%s): %v", root, err)
	}
	return store
}

func newGitRepository(t *testing.T, format gitraw.ObjectFormat, withCommit bool) string {
	t.Helper()
	root := t.TempDir()
	arguments := []string{"init", "--initial-branch=main"}
	if format == gitraw.SHA256 {
		arguments = append(arguments, "--object-format=sha256")
	}
	runGit(t, root, nil, arguments...)
	configureRepository(t, root)
	if withCommit {
		copyMinimalSnapshot(t, root)
		commitAll(t, root, "root")
	}
	return root
}

func tryNewSHA256Repository(t *testing.T) (string, bool) {
	t.Helper()
	root := t.TempDir()
	command := exec.Command("git", "-C", root, "init", "--initial-branch=main", "--object-format=sha256")
	if output, err := command.CombinedOutput(); err != nil {
		t.Logf("git init --object-format=sha256 unavailable: %v: %s", err, output)
		return "", false
	}
	configureRepository(t, root)
	return root, true
}

func configureRepository(t *testing.T, root string) {
	t.Helper()
	runGit(t, root, nil, "config", "core.autocrlf", "false")
	runGit(t, root, nil, "config", "user.name", "Ada")
	runGit(t, root, nil, "config", "user.email", "ada@example.test")
	runGit(t, root, nil, "config", "commit.gpgsign", "false")
}

func commitAll(t *testing.T, root, message string) {
	t.Helper()
	runGit(t, root, nil, "add", "--all")
	environment := []string{
		"GIT_AUTHOR_DATE=2026-08-07T10:00:00+02:00",
		"GIT_COMMITTER_DATE=2026-08-07T10:00:00+02:00",
	}
	runGit(t, root, environment, "commit", "--no-gpg-sign", "-m", message)
}

func runGit(t *testing.T, root string, environment []string, arguments ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", root}, arguments...)...)
	command.Env = append(os.Environ(), environment...)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(arguments, " "), err, output)
	}
	return string(output)
}

func runGitStatus(t *testing.T, root string, environment []string, arguments ...string) int {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", root}, arguments...)...)
	command.Env = append(os.Environ(), environment...)
	output, err := command.CombinedOutput()
	if err == nil {
		return 0
	}
	var exitError *exec.ExitError
	if !errors.As(err, &exitError) {
		t.Fatalf("git %s: %v\n%s", strings.Join(arguments, " "), err, output)
	}
	return exitError.ExitCode()
}

func copyMinimalSnapshot(t *testing.T, destination string) {
	t.Helper()
	source := filepath.Join("..", "..", "examples", "minimal")
	err := filepath.WalkDir(source, func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(source, name)
		if err != nil || relative == "." {
			return err
		}
		target := filepath.Join(destination, relative)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatalf("copy minimal snapshot: %v", err)
	}
}

func writeFile(t *testing.T, name string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, data, mode); err != nil {
		t.Fatal(err)
	}
}

func modifyFile(t *testing.T, name, suffix string) {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, suffix...)
	if err := os.WriteFile(name, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func replaceOnce(t *testing.T, name, old, replacement string) {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(old)) {
		t.Fatalf("%s does not contain %q", name, old)
	}
	data = bytes.Replace(data, []byte(old), []byte(replacement), 1)
	if err := os.WriteFile(name, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPubkeysSurviveManagedProjections(t *testing.T) {
	root := newGitRepository(t, gitraw.SHA1, true)
	data, err := os.ReadFile(filepath.Join("..", "snapshot", "testdata", "alice.pub"))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{".engram/pubkeys/alice.pub", "topics/.engram/pubkeys/local_alias.pub"}
	for _, name := range names {
		writeFile(t, filepath.Join(root, filepath.FromSlash(name)), data, 0o644)
	}
	commitAll(t, root, "add public declarations")
	store := openStore(t, root)
	check := func(s *checker.Snapshot) {
		t.Helper()
		if s == nil || s.Validation.HasErrors() {
			t.Fatalf("invalid projection: %#v", s)
		}
		for _, name := range names {
			if file := s.Tree.Files[name]; file.Role != snapshot.RolePubkey || !bytes.Equal(file.Data, data) {
				t.Fatalf("missing or changed declaration %s", name)
			}
		}
	}
	for _, project := range []func(context.Context) (*SnapshotView, error){store.Working, store.Staged, store.Accepted} {
		view, err := project(t.Context())
		if err != nil || len(view.unprojected) != 0 {
			t.Fatalf("projection = %#v, %v", view, err)
		}
		check(view.Snapshot)
	}
	current, err := store.InspectAcceptedState(t.Context())
	if err != nil || current.Validation.HasErrors() {
		t.Fatalf("accepted state = %v, %v", current.Validation, err)
	}
	check(current.Snapshot)
	audit, err := store.AuditAccepted(t.Context())
	if err != nil || audit.Validation.HasErrors() {
		t.Fatalf("history = %v, %v", audit.Validation, err)
	}
	check(audit.Snapshots[audit.Tip])
}

func TestPubkeyLayoutErrorsRemainCoreFindings(t *testing.T) {
	const dir = "topics/.engram/pubkeys"
	root := newGitRepository(t, gitraw.SHA1, true)
	tip := strings.TrimSpace(runGit(t, root, nil, "rev-parse", "HEAD"))
	blob := strings.TrimSpace(runGit(t, root, nil, "rev-parse", "HEAD:README.md"))
	for _, entry := range []string{
		"160000," + tip + "," + dir + "/module.pub",
		"120000," + blob + "," + dir + "/link.pub",
		"100644," + blob + "," + dir + "/.engram/unknown/file",
	} {
		runGit(t, root, nil, "update-index", "--add", "--cacheinfo", entry)
	}
	check := func(result checker.Result) {
		t.Helper()
		if !hasFinding(result.Findings, "E111", dir) || !hasFinding(result.Findings, "E103", dir+"/link.pub") || hasFinding(result.Findings, "E603", ".") {
			t.Fatalf("findings = %#v", result.Findings)
		}
	}
	validation, changes, err := openStore(t, root).CheckStaged(t.Context())
	if err != nil || validation.Status != checker.StatusIndeterminate || changes != nil {
		t.Fatalf("staged = %v, %v, %v", validation, changes, err)
	}
	check(validation)
	runGit(t, root, nil, "commit", "--no-gpg-sign", "-m", "malformed declarations")
	audit, err := openStore(t, root).AuditAccepted(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	check(audit.Validation)
}
