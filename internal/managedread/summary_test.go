package managedread

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/gitraw"
)

func TestSummaryMatchesFullLineage(t *testing.T) {
	root := newGitRepository(t, gitraw.SHA1, true)
	check := func(wantErrors bool) {
		t.Helper()
		store := openStore(t, root)
		full, err := store.AuditAccepted(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		summary, err := store.AuditSummary(t.Context())
		if err != nil || summary.Tip != full.Tip || summary.Validation.HasErrors() != wantErrors ||
			!reflect.DeepEqual(summary.Validation, full.Validation) || !reflect.DeepEqual(summary.Snapshot.Tree, full.Snapshots[full.Tip].Tree) {
			t.Fatalf("summary disagrees with full audit: %v", err)
		}
	}
	check(false)
	path := filepath.Join(root, "README.md")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	commitAll(t, root, "missing map")
	check(true)
	if err = os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}
	commitAll(t, root, "restore")
	check(true)
}

func TestSummaryReopensItsOwnObjects(t *testing.T) {
	root := newGitRepository(t, gitraw.SHA1, true)
	modifyFile(t, filepath.Join(root, "topics", "why-files.md"), "\nNew bytes.\n")
	commitAll(t, root, "later")
	store := openStore(t, root)
	if _, err := store.AuditSummary(t.Context()); err != nil {
		t.Fatal(err)
	}
	oid := strings.TrimSpace(runGit(t, root, nil, "rev-parse", "HEAD^:topics/why-files.md"))
	if err := os.Remove(filepath.Join(root, ".git", "objects", oid[:2], oid[2:])); err != nil {
		t.Fatal(err)
	}
	if summary, err := store.AuditSummary(t.Context()); summary != nil || !errors.Is(err, gitraw.ErrMissingObject) {
		t.Fatal("reused old bytes", err)
	}
}
