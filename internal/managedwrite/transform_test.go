package managedwrite

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/gitraw"
)

func TestCommitTransformRewritesStagedFileIntoIndexAndWorktree(t *testing.T) {
	fixture := newManagedFixture(t, gitraw.SHA1, "")
	target := filepath.Join(fixture.root, "topics", "why-files.md")
	appendFile(t, target, "\nStaged.\n")
	gitRun(t, fixture.root, "add", "topics/why-files.md")
	var seen []byte
	transform := func(_ context.Context, staged *checker.Snapshot) (map[string][]byte, error) {
		seen = append([]byte(nil), staged.Tree.Files["topics/why-files.md"].Data...)
		return map[string][]byte{"topics/why-files.md": append(append([]byte(nil), seen...), "Transformed.\n"...)}, nil
	}
	result, err := fixture.engine.Commit(t.Context(), Request{Store: fixture.root, Message: "transform", Transform: transform})
	if err != nil || result == nil || !result.Created || !slices.Equal(result.Transformed, []string{"topics/why-files.md"}) {
		t.Fatalf("Commit = %#v, %v", result, err)
	}
	want := append(append([]byte(nil), seen...), "Transformed.\n"...)
	assertBytes(t, target, want)
	if committed := gitOutput(t, fixture.root, "show", "HEAD:topics/why-files.md"); committed != string(bytes.TrimSuffix(want, []byte("\n"))) {
		t.Fatalf("committed = %q", committed)
	}
	if status := gitOutput(t, fixture.root, "status", "--porcelain=v1"); status != "" {
		t.Fatalf("status = %q", status)
	}
	assertNoTransactionArtifacts(t, fixture.root)
}

func TestCommitTransformRefusesUnstagedEditsAndNewPaths(t *testing.T) {
	fixture := newManagedFixture(t, gitraw.SHA1, "")
	target := filepath.Join(fixture.root, "topics", "why-files.md")
	appendFile(t, target, "\nStaged.\n")
	gitRun(t, fixture.root, "add", "topics/why-files.md")
	appendFile(t, target, "Unstaged.\n")
	working := readFile(t, target)
	head := gitOutput(t, fixture.root, "rev-parse", "HEAD")
	index := readFile(t, filepath.Join(fixture.root, ".git", "index"))

	rewrite := func(_ context.Context, staged *checker.Snapshot) (map[string][]byte, error) {
		return map[string][]byte{"topics/why-files.md": []byte("rewritten\n")}, nil
	}
	for _, dryRun := range []bool{false, true} {
		_, err := fixture.engine.Commit(t.Context(), Request{Store: fixture.root, Message: "m", DryRun: dryRun, Transform: rewrite})
		var typedErr *Error
		if !errors.Is(err, ErrTransformUnstaged) || !errors.As(err, &typedErr) || typedErr.Kind != FailureConflict || !slices.Equal(typedErr.Paths, []string{"topics/why-files.md"}) {
			t.Fatalf("dry-run=%v: err = %v", dryRun, err)
		}
	}
	create := func(_ context.Context, staged *checker.Snapshot) (map[string][]byte, error) {
		return map[string][]byte{"topics/invented.md": []byte("new\n")}, nil
	}
	if _, err := fixture.engine.Commit(t.Context(), Request{Store: fixture.root, Message: "m", Transform: create}); KindOf(err) != FailureUsage {
		t.Fatalf("new path err = %v", err)
	}
	assertBytes(t, target, working)
	if gitOutput(t, fixture.root, "rev-parse", "HEAD") != head || !bytes.Equal(readFile(t, filepath.Join(fixture.root, ".git", "index")), index) {
		t.Fatal("refused transform changed HEAD or the index")
	}
	assertNoTransactionArtifacts(t, fixture.root)
}
