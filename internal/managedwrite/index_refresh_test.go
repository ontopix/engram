package managedwrite

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/journal"
	"github.com/ontopix/engram/internal/rendezvous"
)

// refreshIndex rewrites only the stat data of the index, as a git status
// started by a prompt or an editor does.
func refreshIndex(t *testing.T, root string) {
	t.Helper()
	index := filepath.Join(root, ".git", "index")
	before, entries := readFile(t, index), gitOutput(t, root, "ls-files", "--stage", "-v")
	when := time.Now().Add(-time.Duration(1+len(before)%50) * time.Hour)
	if err := os.Chtimes(filepath.Join(root, "README.md"), when, when); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "update-index", "--refresh")
	if bytes.Equal(before, readFile(t, index)) || entries != gitOutput(t, root, "ls-files", "--stage", "-v") {
		t.Fatal("fixture did not refresh only the stat data of the index")
	}
}

func deadOwnerEngine() *Engine {
	return &Engine{OwnerAlive: func(context.Context, rendezvous.Owner) (bool, error) { return false, nil }}
}

func stagedFixture(t *testing.T) *managedFixture {
	t.Helper()
	fixture := newManagedFixture(t, gitraw.SHA1, "")
	appendFile(t, filepath.Join(fixture.root, "topics", "why-files.md"), "\nStaged edit.\n")
	gitRun(t, fixture.root, "add", "topics/why-files.md")
	return fixture
}

func TestCommitToleratesIndexRefreshAfterAcceptance(t *testing.T) {
	for _, phase := range []Phase{PhaseRefUpdated, PhaseIndexReconciled, PhaseWorktreeReconciled} {
		t.Run(string(phase), func(t *testing.T) {
			t.Parallel()
			fixture := stagedFixture(t)
			fixture.engine.Fault = mutateOnceAt(t, phase, func() { refreshIndex(t, fixture.root) })
			if _, err := fixture.engine.Commit(t.Context(), Request{Store: fixture.root, Message: "refreshed"}); err != nil {
				t.Fatal(err)
			}
			if status := gitOutput(t, fixture.root, "status", "--porcelain=v1"); status != "" {
				t.Fatalf("status = %q", status)
			}
			assertNoTransactionArtifacts(t, fixture.root)
		})
	}
}

func TestCommitWaitsForABriefIndexLock(t *testing.T) {
	fixture := stagedFixture(t)
	lock := filepath.Join(fixture.gitDir, "index.lock")
	fixture.engine.Fault = mutateOnceAt(t, PhaseRefUpdated, func() {
		writeFile(t, lock, nil, 0o600)
		time.AfterFunc(time.Second, func() { _ = os.Remove(lock) })
	})
	if _, err := fixture.engine.Commit(t.Context(), Request{Store: fixture.root, Message: "waited"}); err != nil {
		t.Fatal(err)
	}
	assertNoTransactionArtifacts(t, fixture.root)
}

func TestRecoverToleratesOnlyAnIndexRefresh(t *testing.T) {
	for _, phase := range []Phase{PhaseRefUpdated, PhaseIndexReconciled, PhaseWorktreeReconciled} {
		t.Run("refresh/"+string(phase), func(t *testing.T) {
			t.Parallel()
			fixture := stagedFixture(t)
			fixture.engine.Fault = failOnceAt(phase)
			if _, err := fixture.engine.Commit(t.Context(), Request{Store: fixture.root, Message: "interrupted"}); err == nil {
				t.Fatal("commit was not interrupted")
			}
			refreshIndex(t, fixture.root)
			result, err := deadOwnerEngine().Recover(t.Context(), fixture.root)
			if err != nil || !result.Performed {
				t.Fatalf("recovery = %#v, %v", result, err)
			}
			if status := gitOutput(t, fixture.root, "status", "--porcelain=v1"); status != "" {
				t.Fatalf("status = %q", status)
			}
			assertNoTransactionArtifacts(t, fixture.root)
		})
		t.Run("change/"+string(phase), func(t *testing.T) {
			t.Parallel()
			fixture := stagedFixture(t)
			fixture.engine.Fault = failOnceAt(phase)
			if _, err := fixture.engine.Commit(t.Context(), Request{Store: fixture.root, Message: "interrupted"}); err == nil {
				t.Fatal("commit was not interrupted")
			}
			appendFile(t, filepath.Join(fixture.root, "README.md"), "\nA later staged edit.\n")
			gitRun(t, fixture.root, "add", "README.md")
			index, record := readFile(t, filepath.Join(fixture.gitDir, "index")), readFile(t, journal.Path(fixture.gitDir))
			if _, err := deadOwnerEngine().Recover(t.Context(), fixture.root); KindOf(err) != FailureRecovery {
				t.Fatalf("recovery accepted a staged edit: %v", err)
			}
			assertBytes(t, filepath.Join(fixture.gitDir, "index"), index)
			assertBytes(t, journal.Path(fixture.gitDir), record)
		})
	}
}
