//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package commands

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/encrypted/plainblock"
	"github.com/ontopix/engram/internal/testpath"
)

const blockID = "abc12345abc12345abc12345abc12345abc12345abc12345abc12345abc12345"

func blockFixture(t *testing.T) (string, *cli.App) {
	t.Helper()
	root, err := filepath.EvalSymlinks(managedFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	app := cli.NewApp()
	RegisterReferenceAt(app, filepath.Join(t.TempDir(), "config", "hook-trust-v1.json"))
	RegisterEncryptedBlock(app)
	RegisterEncryptedBlock(app)
	return root, app
}

// Reject every network verb before system Git can run it. Count attempts
// separately from the command outcome, including failed observations.
func trapNetworkGit(t *testing.T) func() {
	t.Helper()
	return mockTransport(t, "")
}

// With a root, simulate an up-to-date remote for one ordinary sync.
func mockTransport(t *testing.T, root string) func() {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	reply := ""
	if root != "" {
		reply = fmt.Sprintf(`if [ "$arg" = ls-remote ]; then
    tip=$(%s -C %s rev-parse HEAD) || exit 92
    printf '%%s\trefs/heads/main\n' "$tip"
    exit 0
  fi`, quote(git), quote(root))
	}
	script := fmt.Sprintf(`#!/bin/sh
for arg do
 case "$arg" in
 clone|fetch|pull|push|ls-remote|request-pull|submodule|upload-pack|receive-pack)
  echo "$arg" >> %s
  %s
  exit 91
 esac
done
exec %s "$@"
`, quote(log), reply, quote(git))
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return func() {
		t.Helper()
		got, err := os.ReadFile(log)
		if root != "" {
			if err != nil || string(got) != "ls-remote\n" {
				t.Fatalf("ordinary sync attempts = %q (%v)", got, err)
			}
		} else if !os.IsNotExist(err) {
			t.Fatalf("unexpected transport dispatch %q (%v)", got, err)
		}
	}
}

func TestEncryptedBlockPreservesUnmarkedGrant(t *testing.T) {
	root, app := blockFixture(t)
	installManagedGuard(t, root)
	syntheticRemote(t, root)
	defer mockTransport(t, root)()
	assertEnvelope(t, runApp(t, app, root, "config", "sync", "grant"), "config.sync.grant", cli.OutcomeOK, 0)
	got := commitChange(t, app, root, "topics/why-files.md", "Ordinary commit.")
	assertEnvelope(t, got, "commit", cli.OutcomeOK, 0)
	report, ok := decodeObject(t, got.Result)["sync"].(map[string]any)
	if !ok || report["trigger"] != "grant" || report["outcome"] != "ok" {
		t.Fatalf("lost ordinary synchronization: %s", got.Result)
	}
}

func TestEncryptedBlockRemoteFromOrdinaryCheckout(t *testing.T) {
	root, app := blockFixture(t)
	remote, _ := blockFixture(t)
	installManagedGuard(t, root)
	appendFile(t, filepath.Join(root, ".git", "config"), fmt.Sprintf(`
[remote "origin"]
	url = %s
[remote "admin"]
	url = %s
[remote "redirect"]
	url = %s
	pushurl = %s
[branch "main"]
	remote = origin
	merge = refs/heads/main
`, testpath.FileURL(remote), testpath.FileURL(filepath.Join(remote, ".git")),
		testpath.FileURL(t.TempDir()), testpath.FileURL(remote)))
	defer trapNetworkGit(t)()
	// Both spellings work until the other checkout becomes protected.
	for _, name := range []string{"admin", "origin"} {
		assertEnvelope(t, runApp(t, app, root, "config", "sync", "grant", name), "config.sync.grant", cli.OutcomeOK, 0)
	}
	if err := plainblock.Mark(t.Context(), remote, blockID); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"pull"}, {"pull", "admin"}, {"push"}, {"push", "admin"}, {"push", "redirect"},
		{"sync"}, {"sync", "admin"}, {"shared", "origin", "--refresh"},
		{"shared", "admin", "--refresh"}, {"config", "sync", "grant", "origin"},
	} {
		got := runApp(t, app, root, args...)
		if got.ExitStatus != 2 || got.Outcome != cli.OutcomeError || got.Error == nil ||
			!strings.Contains(got.Error.Message, "plaintext") || strings.Contains(got.Error.Message, remote) {
			t.Fatalf("%v did not reject the marked file remote: %#v", args, got)
		}
	}
	// A grant issued before enrollment must not bypass selection. Preserve
	// the newly accepted commit and report the blocked synchronization.
	got := commitChange(t, app, root, "topics/why-files.md", "Local edit.")
	assertEnvelope(t, got, "commit", cli.OutcomeIssues, 1)
	result := decodeObject(t, got.Result)
	report, ok := result["sync"].(map[string]any)
	if !ok || report["trigger"] != "grant" || report["outcome"] != "error" ||
		result["commit"] != head(t, root) || !bytes.Contains(got.Result, []byte("plaintext")) {
		t.Fatalf("unexpected commit result: %s", got.Result)
	}
}

func assertPlaintextDenied(t *testing.T, got wireEnvelope) {
	t.Helper()
	if got.Outcome != cli.OutcomeError || got.ExitStatus != 2 || got.Error == nil ||
		got.Error.Kind != cli.ErrorTrust || !strings.Contains(got.Error.Message, "plaintext") ||
		strings.Contains(got.Error.Message, blockID) || string(got.Result) != "{}" {
		t.Fatalf("expected redacted transport denial, got %#v (%s)", got, got.Result)
	}
}

func syntheticRemote(t *testing.T, root string) {
	t.Helper()
	appendFile(t, filepath.Join(root, ".git", "config"), fmt.Sprintf(`
[remote "origin"]
	url = %s
[branch "main"]
	remote = origin
	merge = refs/heads/main
`, testpath.FileURL(t.TempDir())))
}

func TestEncryptedBlockMarkedAndLinked(t *testing.T) {
	root, app := blockFixture(t)
	if err := plainblock.Mark(t.Context(), root, blockID); err != nil {
		t.Fatal(err)
	}
	syntheticRemote(t, root)
	side := filepath.Join(t.TempDir(), "linked")
	managedGit(t, root, "worktree", "add", "-b", "side", side)
	defer trapNetworkGit(t)()
	for _, path := range []string{root, side} {
		for _, args := range [][]string{
			{"push", "origin", "main"}, {"sync", "origin"}, {"pull", "origin", "--if-stale", "5m"},
			{"shared", "origin", "--refresh"}, {"config", "sync", "grant", "origin"},
			{"commit", "-m", "private", "--sync"},
		} {
			assertPlaintextDenied(t, runApp(t, app, path, args...))
		}
		assertEnvelope(t, runApp(t, app, path, "config", "sync", "show"), "config.sync.show", cli.OutcomeOK, 0)
	}
	t.Chdir(filepath.Join(side, "topics"))
	var out, diag bytes.Buffer
	if code := app.Run(t.Context(), []string{"push", "origin"}, &out, &diag); code != 2 ||
		out.Len() != 0 || !strings.Contains(diag.String(), "plaintext") || strings.Contains(diag.String(), root) {
		t.Fatalf("discovered worktree: %d %q %q", code, out.String(), diag.String())
	}
}

func TestEncryptedBlockCommitSuppressesInheritedGrant(t *testing.T) {
	root, app := blockFixture(t)
	installManagedGuard(t, root)
	defer trapNetworkGit(t)()
	path := filepath.Join(root, ".git", "config")
	base := readFileForTest(t, path)
	syntheticRemote(t, root)
	configured := readFileForTest(t, path)
	assertEnvelope(t, runApp(t, app, root, "config", "sync", "grant"), "config.sync.grant", cli.OutcomeOK, 0)
	if err := os.WriteFile(path, base, 0600); err != nil {
		t.Fatal(err)
	}
	if err := plainblock.Mark(t.Context(), root, blockID); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, configured, 0600); err != nil {
		t.Fatal(err)
	}
	if show := decodeObject(t, runApp(t, app, root, "config", "sync", "show").Result); show["status"] != "active" {
		t.Fatalf("expected a live inherited grant: %v", show)
	}
	for i, args := range [][]string{nil, {"--no-sync"}} {
		before := head(t, root)
		got := commitChange(t, app, root, "topics/why-files.md", fmt.Sprintf("Local change %d.", i), args...)
		assertEnvelope(t, got, "commit", cli.OutcomeOK, 0)
		if decodeObject(t, got.Result)["sync"] != nil || before == head(t, root) {
			t.Fatalf("expected local acceptance only: %s", got.Result)
		}
	}
	assertEnvelope(t, runApp(t, app, root, "config", "sync", "revoke"), "config.sync.revoke", cli.OutcomeOK, 0)
}

func acceptSyntheticKey(t *testing.T, root, scope string) string {
	t.Helper()
	name := filepath.Join(scope, ".engram", "pubkeys", "example.pub")
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("synthetic\n"), 0600); err != nil {
		t.Fatal(err)
	}
	managedGit(t, root, "add", "--", name)
	managedGit(t, root, "commit", "--no-verify", "-m", "Introduce key")
	return name
}

func TestEncryptedBlockAcceptedKeysAndRetiredAncestors(t *testing.T) {
	for _, scope := range []string{".", "topics"} {
		t.Run(scope, func(t *testing.T) {
			root, app := blockFixture(t)
			syntheticRemote(t, root)
			defer trapNetworkGit(t)()
			name := acceptSyntheticKey(t, root, scope)
			managedGit(t, root, "rm", "-q", "--", name)
			for _, retired := range []bool{false, true} {
				if retired {
					managedGit(t, root, "commit", "--no-verify", "-m", "Retire key")
				}
				for _, args := range [][]string{{"push"}, {"sync"}, {"pull"}, {"commit", "-m", "test", "--sync"}, {"config", "sync", "grant"}} {
					assertPlaintextDenied(t, runApp(t, app, root, args...))
				}
			}
		})
	}
}

func TestEncryptedBlockPostAcceptance(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		root, app := blockFixture(t)
		syntheticRemote(t, root)
		noNetwork := trapNetworkGit(t)
		registry := filepath.Join(t.TempDir(), "config", "hooks.json")
		// Model an acceptance hook introducing the first key. Install a real
		// Git object without relying on the base checker's projection rules.
		app.Handlers[cli.CommandCommit] = cli.HandlerFunc(func(_ context.Context, _ *cli.Invocation) cli.Result {
			acceptSyntheticKey(t, root, "topics")
			tip := head(t, root)
			return cli.Result{Outcome: cli.OutcomeOK, Value: commitCommandResult{Created: true, Commit: &tip}}
		})
		RegisterClonesyncAt(app, registry)
		RegisterOperationLease(app)
		RegisterEncryptedBlock(app)
		args := []string{"commit", "-m", "accept"}
		if explicit {
			args = append(args, "--sync")
		} else {
			assertEnvelope(t, runApp(t, app, root, "config", "sync", "grant"), "config.sync.grant", cli.OutcomeOK, 0)
		}
		got := runApp(t, app, root, args...)
		result := decodeObject(t, got.Result)
		if result["created"] != true || result["commit"] != head(t, root) {
			t.Fatalf("lost accepted result: %s", got.Result)
		}
		if explicit {
			assertEnvelope(t, got, "commit", cli.OutcomeIssues, 1)
			if report, ok := result["sync"].(map[string]any); !ok || report["outcome"] != "error" {
				t.Fatalf("missing blocked sync report: %s", got.Result)
			}
		} else {
			assertEnvelope(t, got, "commit", cli.OutcomeOK, 0)
			if result["sync"] != nil {
				t.Fatal("automatic synchronization was not suppressed")
			}
		}
		noNetwork()
	}
}

func TestEncryptedBlockAcquisitionPreflightsAllAttachments(t *testing.T) {
	root, app := blockFixture(t)
	if err := plainblock.Mark(t.Context(), root, blockID); err != nil {
		t.Fatal(err)
	}
	defer trapNetworkGit(t)()
	project := t.TempDir()
	link := filepath.Join(project, "store alias")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{root, link, filepath.Join(root, ".git")} {
		got := runSetupAppJSON(t, app, "clone", testpath.FileURL(path), filepath.Join(project, "new"), "--format", "json")
		assertPlaintextDenied(t, got)
	}
	missing := testpath.FileURL(filepath.Join(project, "missing.git"))
	for _, url := range []string{testpath.FileURL(link), testpath.FileURL(filepath.Join(project, "other.git"))} {
		config := fmt.Sprintf("version: 1\nharness: codex\nattachments:\n  - name: first\n    url: %q\n  - name: protected\n    url: %q\n", missing, url)
		if err := os.WriteFile(filepath.Join(project, "engram.yaml"), []byte(config), 0600); err != nil {
			t.Fatal(err)
		}
		assertPlaintextDenied(t, runSetupAppJSON(t, app, "setup", "--project", project, "--format", "json"))
		if _, err := os.Lstat(filepath.Join(project, ".gitignore")); !os.IsNotExist(err) {
			t.Fatal("setup mutated the project before checking all attachments")
		}
		if url == testpath.FileURL(link) {
			dest := filepath.Join(project, ".memory", "protected")
			if err := os.Mkdir(filepath.Dir(dest), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(root, dest); err != nil {
				t.Fatal(err)
			}
			assertPlaintextDenied(t, runSetupAppJSON(t, app, "clone", missing, dest, "--format", "json"))
		}
	}
}

func TestEncryptedBlockOnlyGuardsTransport(t *testing.T) {
	root, app := blockFixture(t)
	if err := plainblock.Mark(t.Context(), root, blockID); err != nil {
		t.Fatal(err)
	}
	// A damaged marker still vetoes ordinary transport.
	if err := os.WriteFile(filepath.Join(root, ".git", "engram-encrypted-v1"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	inner := cli.HandlerFunc(func(_ context.Context, inv *cli.Invocation) cli.Result {
		if inv.Command.Name == cli.CommandCommit && !inv.Options.Has("dry-run") && !inv.Options.Has("no-sync") {
			t.Fatal("commit capable of consulting an inherited grant")
		}
		return cli.Result{Outcome: cli.OutcomeOK}
	})
	for name := range app.Handlers {
		app.Handlers[name] = inner
	}
	const encrypted cli.CommandName = "encrypted.sync"
	app.Handlers[encrypted] = inner
	RegisterEncryptedBlock(app)
	assertPlaintextDenied(t, runApp(t, app, root, "push"))
	assertPlaintextDenied(t, runApp(t, app, root, "pull", "--abort"))
	assertPlaintextDenied(t, runApp(t, app, root, "pull", "--continue"))
	for _, args := range [][]string{
		{"shared"}, {"status"}, {"config", "sync", "show"}, {"config", "sync", "revoke"},
		{"commit", "--dry-run"}, {"commit", "-m", "ok"}, {"commit", "--no-sync", "-m", "ok"},
	} {
		if result := runApp(t, app, root, args...); result.Outcome != cli.OutcomeOK {
			t.Fatalf("local operation %v failed: %#v", args, result)
		}
	}
	for _, name := range []cli.CommandName{encrypted, cli.CommandInit, cli.CommandAdd, cli.CommandNew, cli.CommandSetup} {
		if _, unchanged := app.Handlers[name].(cli.HandlerFunc); !unchanged {
			t.Fatalf("wrapped %v", name)
		}
	}
}

func TestEncryptedBlockUsesAcceptedHistoryOnly(t *testing.T) {
	root, app := blockFixture(t)
	key := filepath.Join(root, ".engram", "pubkeys", "draft.pub")
	if err := os.MkdirAll(filepath.Dir(key), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("only a draft"), 0600); err != nil {
		t.Fatal(err)
	}
	managedGit(t, root, "add", "--", key)
	for _, name := range []cli.CommandName{cli.CommandPush, cli.CommandSync, cli.CommandCommit, cli.CommandConfigSyncGrant} {
		app.Handlers[name] = cli.HandlerFunc(func(_ context.Context, inv *cli.Invocation) cli.Result {
			if inv.Options.Has("no-sync") {
				t.Fatal("unmarked commit suppressed synchronization")
			}
			return cli.Result{Outcome: cli.OutcomeOK}
		})
	}
	RegisterEncryptedBlock(app)
	for _, args := range [][]string{{"push"}, {"sync"}, {"commit", "-m", "test"}, {"config", "sync", "grant"}} {
		if got := runApp(t, app, root, args...); got.Outcome != cli.OutcomeOK {
			t.Fatalf("unaccepted key blocked %v: %#v", args, got)
		}
	}
	// A missing parent makes even an apparently unkeyed tip inconclusive.
	before := head(t, root)
	managedGit(t, root, "commit", "--allow-empty", "--only", "-m", "plain")
	if err := os.Remove(filepath.Join(root, ".git", "objects", before[:2], before[2:])); err != nil {
		t.Fatal(err)
	}
	assertPlaintextDenied(t, runApp(t, app, root, "sync"))
	assertPlaintextDenied(t, runApp(t, app, root, "push"))
}
