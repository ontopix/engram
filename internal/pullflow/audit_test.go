package pullflow

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/gitraw"
)

// Count actual Git invocations across both audit entry points, including
// portable validation. A second projection must not launch more readers.
func TestLineageAuditsUseOneBatchPerTraversal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process counter requires a POSIX shell")
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.CopyFS(root, os.DirFS(filepath.Join(pullRepositoryRoot(t), "examples", "minimal"))); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "init", "--initial-branch=main")
	configureTestIdentity(t, root)
	gitTest(t, root, "add", "--all")
	gitTest(t, root, "commit", "-m", "root")
	bin := t.TempDir()
	log := filepath.Join(bin, "batches")
	const wrapper = `#!/bin/sh
for arg in "$@"; do
    if [ "$arg" = cat-file ]; then
        printf '%s\n' "$arg" >> "$BATCH_LOG"
    fi
done
exec "$REAL_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BATCH_LOG", log)
	t.Setenv("REAL_GIT", git)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	store := openStore(t, root)
	repository := store.Repository()
	batches := 0
	checkCount := func(label string) {
		t.Helper()
		data := readTestFile(t, log)
		count := strings.Count(string(data), "cat-file\n")
		if count-batches != 1 {
			t.Errorf("%s started %d cat-file processes, want 1", label, count-batches)
		}
		batches = count
	}
	checkBoth := func(commits int) {
		t.Helper()
		local, err := store.AuditAccepted(t.Context())
		if err != nil || len(local.Audits) != commits || local.Validation.HasErrors() {
			t.Fatalf("local audit: %#v, %v", local, err)
		}
		checkCount("local")
		// The repository handle still names the first commit. Incoming
		// validation must use the explicit tip even when it differs.
		tip, err := gitraw.ParseOID(repository.Format, testTip(t, root))
		if err != nil {
			t.Fatal(err)
		}
		incoming, err := auditIncoming(t.Context(), repository, tip)
		if err != nil {
			t.Fatal(err)
		}
		checkCount("incoming")
		if err := requireCompleteIncoming(incoming); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(incoming.Audits, local.Audits) || !reflect.DeepEqual(incoming.Validation, local.Validation) || !reflect.DeepEqual(incoming.Raw, local.Raw) {
			t.Fatalf("incoming and local audits differ at %s", tip)
		}
	}
	checkBoth(1)
	for i := 2; i <= 6; i++ {
		appendTestFile(t, filepath.Join(root, "topics", "why-files.md"), fmt.Sprintf("\nRevision %d.\n", i))
		gitTest(t, root, "commit", "-am", "revision")
	}
	checkBoth(6)
	gitTest(t, root, "repack", "-ad")
	checkBoth(6)
}
