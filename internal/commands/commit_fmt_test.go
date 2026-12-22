package commands

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/cli"
)

const fmtNewNoteLine = "- [new-note](new-note.md) — A note staged without its catalog entry."

func writeFmtNote(t *testing.T, root, name, description string) {
	t.Helper()
	body := "---\ntype: note@v1\ndescription: \"" + description + "\"\n---\n# " + strings.TrimSuffix(name, ".md") + "\n\n" + description + "\n"
	if err := os.WriteFile(filepath.Join(root, "topics", name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fmtFixture is a managed store with one staged record that the topics
// catalog does not list yet.
func fmtFixture(t *testing.T) string {
	t.Helper()
	root := managedFixture(t)
	writeFmtNote(t, root, "new-note.md", "A note staged without its catalog entry.")
	managedGit(t, root, "add", "topics/new-note.md")
	return root
}

func fmtPaths(t *testing.T, result map[string]any) []string {
	t.Helper()
	section, ok := result["fmt"].(map[string]any)
	if !ok {
		t.Fatalf("fmt = %#v", result["fmt"])
	}
	items := section["paths"].([]any)
	paths := make([]string, len(items))
	for index, item := range items {
		paths[index] = item.(string)
	}
	return paths
}

func TestCommitWithoutFmtStillRejectsStaleCatalogWithE405(t *testing.T) {
	root := fmtFixture(t)
	installManagedGuard(t, root)
	readme := filepath.Join(root, "topics", "README.md")
	beforeReadme := readFileForTest(t, readme)
	beforeHead := managedGit(t, root, "rev-parse", "HEAD")

	envelope := runAcceptanceJSON(t, root, "commit", "-m", "Add note", "--format", "json")
	assertEnvelope(t, envelope, "commit", cli.OutcomeIssues, 1)
	result := decodeObject(t, envelope.Result)
	if _, present := result["fmt"]; present {
		t.Fatalf("commit without --fmt reported fmt: %#v", result)
	}
	found := false
	for _, item := range result["validation"].(map[string]any)["findings"].([]any) {
		finding := item.(map[string]any)
		if finding["code"] == "E405" && finding["path"] == "topics/README.md" {
			found = true
		}
	}
	if !found {
		t.Fatalf("findings lack E405 for topics/README.md: %#v", result["validation"])
	}
	if managedGit(t, root, "rev-parse", "HEAD") != beforeHead || !bytes.Equal(readFileForTest(t, readme), beforeReadme) {
		t.Fatal("rejected commit changed HEAD or the README")
	}
}

func TestCommitFmtRegeneratesStagedCatalogAndCommits(t *testing.T) {
	root := fmtFixture(t)
	installManagedGuard(t, root)

	envelope := runAcceptanceJSON(t, root, "commit", "-m", "Add note", "--fmt", "--format", "json")
	assertEnvelope(t, envelope, "commit", cli.OutcomeOK, 0)
	result := decodeObject(t, envelope.Result)
	assertExactKeys(t, result, "dry_run", "created", "commit", "changes", "validation", "sync", "fmt")
	if result["created"] != true || result["commit"] == nil {
		t.Fatalf("commit = %#v", result)
	}
	if got := fmtPaths(t, result); !reflect.DeepEqual(got, []string{"topics/README.md"}) {
		t.Fatalf("fmt paths = %v", got)
	}
	assertChanges(t, result["changes"], []string{"modified:topics/README.md", "added:topics/new-note.md"})
	if findings := result["validation"].(map[string]any)["findings"].([]any); len(findings) != 0 {
		t.Fatalf("findings = %#v", findings)
	}
	committed := managedGit(t, root, "show", "HEAD:topics/README.md")
	if !strings.Contains(committed, fmtNewNoteLine) {
		t.Fatalf("committed catalog lacks the new note:\n%s", committed)
	}
	if string(readFileForTest(t, filepath.Join(root, "topics", "README.md"))) != committed {
		t.Fatal("worktree README is not the committed README")
	}
	if status := managedGit(t, root, "status", "--porcelain=v1"); status != "" {
		t.Fatalf("commit --fmt left dirty state: %q", status)
	}
	check := runAcceptanceJSON(t, root, "check", "--format", "json")
	assertEnvelope(t, check, "check", cli.OutcomeOK, 0)
}

func TestCommitFmtWithNothingToFormatReportsEmptyPaths(t *testing.T) {
	root := managedFixture(t)
	installManagedGuard(t, root)
	appendFile(t, filepath.Join(root, "topics", "why-files.md"), "\nAnother sentence.\n")
	managedGit(t, root, "add", "topics/why-files.md")

	envelope := runAcceptanceJSON(t, root, "commit", "-m", "Edit body", "--fmt", "--format", "json")
	assertEnvelope(t, envelope, "commit", cli.OutcomeOK, 0)
	result := decodeObject(t, envelope.Result)
	if got := fmtPaths(t, result); len(got) != 0 {
		t.Fatalf("fmt paths = %v", got)
	}
	assertChanges(t, result["changes"], []string{"modified:topics/why-files.md"})
}

func TestCommitFmtUsesOnlyStagedBytes(t *testing.T) {
	root := fmtFixture(t)
	installManagedGuard(t, root)
	// An untracked sibling record and an unstaged description change must
	// not reach the regenerated catalog.
	writeFmtNote(t, root, "untracked-note.md", "Never staged, never listed.")
	why := filepath.Join(root, "topics", "why-files.md")
	original := readFileForTest(t, why)
	unstaged := bytes.Replace(original, []byte("Why this store is plain markdown files instead of a database."), []byte("An unstaged description."), 1)
	if err := os.WriteFile(why, unstaged, 0o644); err != nil {
		t.Fatal(err)
	}

	envelope := runAcceptanceJSON(t, root, "commit", "-m", "Add note", "--fmt", "--format", "json")
	assertEnvelope(t, envelope, "commit", cli.OutcomeOK, 0)
	if got := fmtPaths(t, decodeObject(t, envelope.Result)); !reflect.DeepEqual(got, []string{"topics/README.md"}) {
		t.Fatalf("fmt paths = %v", got)
	}
	committed := managedGit(t, root, "show", "HEAD:topics/README.md")
	if !strings.Contains(committed, fmtNewNoteLine) {
		t.Fatalf("committed catalog lacks the staged note:\n%s", committed)
	}
	if strings.Contains(committed, "untracked-note") || strings.Contains(committed, "An unstaged description.") {
		t.Fatalf("committed catalog leaked working-tree bytes:\n%s", committed)
	}
	if !strings.Contains(committed, "Why this store is plain markdown files instead of a database.") {
		t.Fatalf("committed catalog lost the staged description:\n%s", committed)
	}
	if string(readFileForTest(t, filepath.Join(root, "topics", "README.md"))) != committed {
		t.Fatal("worktree README is not the committed README")
	}
	if !bytes.Equal(readFileForTest(t, why), unstaged) {
		t.Fatal("commit --fmt changed an unstaged edit")
	}
	if status := managedGit(t, root, "status", "--porcelain=v1"); status != " M topics/why-files.md\n?? topics/untracked-note.md\n" {
		t.Fatalf("status = %q", status)
	}
}

func TestCommitFmtRefusesReadmeWithUnstagedEdits(t *testing.T) {
	root := fmtFixture(t)
	installManagedGuard(t, root)
	readme := filepath.Join(root, "topics", "README.md")
	appendFile(t, readme, "\nAn unstaged README paragraph.\n")
	beforeReadme := readFileForTest(t, readme)
	beforeIndex := readFileForTest(t, filepath.Join(root, ".git", "index"))
	beforeHead := managedGit(t, root, "rev-parse", "HEAD")

	for _, arguments := range [][]string{
		{"commit", "-m", "Add note", "--fmt", "--format", "json"},
		{"commit", "--dry-run", "--fmt", "--format", "json"},
	} {
		envelope := runAcceptanceJSON(t, root, arguments...)
		assertEnvelope(t, envelope, "commit", cli.OutcomeError, 2)
		if envelope.Error == nil || envelope.Error.Kind != cli.ErrorConflict ||
			!strings.Contains(envelope.Error.Message, `"topics/README.md"`) || !strings.Contains(envelope.Error.Message, "unstaged") {
			t.Fatalf("%v: error = %#v", arguments, envelope.Error)
		}
		if !bytes.Equal(readFileForTest(t, readme), beforeReadme) ||
			!bytes.Equal(readFileForTest(t, filepath.Join(root, ".git", "index")), beforeIndex) ||
			managedGit(t, root, "rev-parse", "HEAD") != beforeHead {
			t.Fatalf("%v: refused commit --fmt mutated the README, index, or HEAD", arguments)
		}
	}
}

func TestCommitFmtAcceptsWorktreeReadmeAlreadyFormatted(t *testing.T) {
	root := fmtFixture(t)
	installManagedGuard(t, root)
	// engram fmt on the worktree after staging leaves the README unstaged
	// but equal to what --fmt regenerates: that is not a conflicting edit.
	format := runFmtJSON(t, root)
	assertEnvelope(t, format, "fmt", cli.OutcomeOK, 0)

	envelope := runAcceptanceJSON(t, root, "commit", "-m", "Add note", "--fmt", "--format", "json")
	assertEnvelope(t, envelope, "commit", cli.OutcomeOK, 0)
	if status := managedGit(t, root, "status", "--porcelain=v1"); status != "" {
		t.Fatalf("status = %q", status)
	}
}

func TestCommitFmtDryRunPreviewsWithoutSideEffects(t *testing.T) {
	root := fmtFixture(t)
	readme := filepath.Join(root, "topics", "README.md")
	beforeReadme := readFileForTest(t, readme)
	beforeIndex := readFileForTest(t, filepath.Join(root, ".git", "index"))
	beforeHead := managedGit(t, root, "rev-parse", "HEAD")

	envelope := runAcceptanceJSON(t, root, "commit", "--dry-run", "--fmt", "--format", "json")
	assertEnvelope(t, envelope, "commit", cli.OutcomeOK, 0)
	result := decodeObject(t, envelope.Result)
	if result["dry_run"] != true || result["created"] != false || result["commit"] != nil {
		t.Fatalf("dry-run = %#v", result)
	}
	if got := fmtPaths(t, result); !reflect.DeepEqual(got, []string{"topics/README.md"}) {
		t.Fatalf("fmt paths = %v", got)
	}
	assertChanges(t, result["changes"], []string{"modified:topics/README.md", "added:topics/new-note.md"})
	if findings := result["validation"].(map[string]any)["findings"].([]any); len(findings) != 0 {
		t.Fatalf("findings = %#v", findings)
	}
	if !bytes.Equal(readFileForTest(t, readme), beforeReadme) ||
		!bytes.Equal(readFileForTest(t, filepath.Join(root, ".git", "index")), beforeIndex) ||
		managedGit(t, root, "rev-parse", "HEAD") != beforeHead {
		t.Fatal("dry-run changed the README, index, or HEAD")
	}
	if _, err := os.Lstat(filepath.Join(root, ".git", "hooks", "pre-commit")); err == nil {
		t.Fatal("dry-run installed integration")
	}
}

func TestCommitFmtWithNoSync(t *testing.T) {
	root := fmtFixture(t)
	installManagedGuard(t, root)
	envelope := runAcceptanceJSON(t, root, "commit", "-m", "Add note", "--fmt", "--no-sync", "--format", "json")
	assertEnvelope(t, envelope, "commit", cli.OutcomeOK, 0)
	result := decodeObject(t, envelope.Result)
	if result["created"] != true || result["sync"] != nil {
		t.Fatalf("commit = %#v", result)
	}
}

func runFmtJSON(t *testing.T, root string) wireEnvelope {
	t.Helper()
	app := cli.NewApp()
	RegisterDraft(app)
	return runApp(t, app, root, "fmt")
}
