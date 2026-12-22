//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package commands

import (
	"bytes"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/encrypted/plainblock"
)

// On an encrypted (engram-scoped/v1) clone, local acceptance runs on the
// plaintext checkout: --fmt formats the staged candidate there, and the
// transport veto still withholds any plaintext synchronization.
func TestCommitFmtOnEncryptedClone(t *testing.T) {
	root, app := blockFixture(t)
	installManagedGuard(t, root)
	if err := plainblock.Mark(t.Context(), root, blockID); err != nil {
		t.Fatal(err)
	}
	defer trapNetworkGit(t)()
	writeFmtNote(t, root, "new-note.md", "A note staged without its catalog entry.")
	managedGit(t, root, "add", "topics/new-note.md")
	readme := filepath.Join(root, "topics", "README.md")
	before := readFileForTest(t, readme)

	preview := runApp(t, app, root, "commit", "--dry-run", "--fmt")
	assertEnvelope(t, preview, "commit", cli.OutcomeOK, 0)
	if got := fmtPaths(t, decodeObject(t, preview.Result)); !reflect.DeepEqual(got, []string{"topics/README.md"}) {
		t.Fatalf("dry-run fmt paths = %v", got)
	}
	if !bytes.Equal(readFileForTest(t, readme), before) {
		t.Fatal("dry-run changed the README")
	}

	for _, args := range [][]string{{"commit", "-m", "Add note", "--fmt"}, {"commit", "-m", "Add note", "--fmt", "--no-sync"}} {
		got := runApp(t, app, root, args...)
		assertEnvelope(t, got, "commit", cli.OutcomeOK, 0)
		result := decodeObject(t, got.Result)
		if result["sync"] != nil {
			t.Fatalf("%v synchronized: %s", args, got.Result)
		}
		if args[len(args)-1] == "--fmt" {
			if result["created"] != true || !reflect.DeepEqual(fmtPaths(t, result), []string{"topics/README.md"}) {
				t.Fatalf("%v = %s", args, got.Result)
			}
		} else if result["created"] != false || len(fmtPaths(t, result)) != 0 {
			t.Fatalf("%v on a clean index = %s", args, got.Result)
		}
	}
	if committed := managedGit(t, root, "show", "HEAD:topics/README.md"); !strings.Contains(committed, fmtNewNoteLine) {
		t.Fatalf("committed catalog lacks the new note:\n%s", committed)
	}
	if status := managedGit(t, root, "status", "--porcelain=v1"); status != "" {
		t.Fatalf("status = %q", status)
	}
}
