package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/advisorylock"
	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/clonesync"
	"github.com/ontopix/engram/internal/commands"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/pullflow"
	"github.com/ontopix/engram/internal/syncstate"
	"github.com/ontopix/engram/internal/testpath"
)

func TestRetainedCatalogResolution(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The only remote is another disposable managed store on disk.
	a, b := filepath.Join(root, "a"), filepath.Join(root, "b")
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", root)
	t.Chdir(root)
	if err := os.WriteFile(filepath.Join(root, ".gitconfig"), []byte("[user]\nname = Alice\nemail = alice@example.test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	app := cli.NewApp()
	commands.RegisterReferenceAt(app, filepath.Join(root, "trust.json"))
	engram := func(want int, args ...string) json.RawMessage {
		t.Helper()
		var out, stderr bytes.Buffer
		code := app.Run(t.Context(), append([]string{"--format", "json"}, args...), &out, &stderr)
		var envelope struct{ Result json.RawMessage }
		if code != want || json.Unmarshal(out.Bytes(), &envelope) != nil {
			t.Fatalf("%v returned %d: %s %s", args, code, out.String(), stderr.String())
		}
		return envelope.Result
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", b}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	engram(0, "init", a)
	engram(0, "clone", testpath.FileURL(a), b)
	git("config", "user.name", "Bob")
	git("config", "user.email", "bob@example.test")
	add := func(store, name string) []byte {
		t.Helper()
		engram(0, "--store", store, "new", "note@v1", name, "--description", "Note about "+name)
		engram(0, "--store", store, "add", name, "README.md")
		engram(0, "--store", store, "commit", "-m", "Record "+name)
		return read(t, filepath.Join(store, name))
	}
	alpha := add(a, "alpha.md")
	beta := add(b, "beta.md")
	source := git("rev-parse", "HEAD")
	syncConflict := func(want clonesync.ReplayDisposition, options ...string) {
		t.Helper()
		var result clonesync.Result
		raw := engram(1, append([]string{"--store", b, "sync"}, options...)...)
		if json.Unmarshal(raw, &result) != nil || result.Stop == nil || result.Stop.Replay != want ||
			!slices.Equal(result.Stop.Paths, []string{"README.md"}) || result.Published != 0 {
			t.Fatalf("unexpected sync: %s", raw)
		}
	}
	syncConflict(clonesync.ReplayAborted)
	if err := run(t.Context(), []string{"preview", b}, io.Discard); !errors.Is(err, pullflow.ErrNoActiveReplay) || git("rev-parse", "HEAD") != source {
		t.Fatalf("preview after abort: %v", err)
	}
	// A later local commit is still queued when replay stops. The proposal
	// must use the conflicting source, leaving later work to --continue.
	later := append(bytes.Clone(beta), []byte("\nAdded later.\n")...)
	if err := os.WriteFile(filepath.Join(b, "beta.md"), later, 0644); err != nil {
		t.Fatal(err)
	}
	engram(0, "--store", b, "add", "beta.md")
	engram(0, "--store", b, "commit", "-m", "Follow-up")
	original := git("rev-parse", "HEAD")
	syncConflict(clonesync.ReplayRetained, "--keep-replay")
	private := git("rev-parse", "HEAD")
	var preview bytes.Buffer
	if err := run(t.Context(), []string{"preview", b}, &preview); err != nil {
		t.Fatal(err)
	}
	var plan pullflow.CatalogProposal
	if err := json.Unmarshal(preview.Bytes(), &plan); err != nil || plan.Staged || len(plan.SHA256) != 64 ||
		plan.Source != strings.TrimSpace(source) || len(plan.Changes) != 2 || len(plan.SourceChanges) != 2 ||
		!strings.Contains(plan.Catalogs["README.md"], "(alpha.md)") || !strings.Contains(plan.Catalogs["README.md"], "(beta.md)") {
		t.Fatalf("preview: %s, %v", preview.String(), err)
	}
	stage := func(id string) error { return run(t.Context(), []string{"stage", b, id}, io.Discard) }
	if err := stage(strings.Repeat("0", 64)); err == nil {
		t.Fatal("stale approval succeeded")
	}
	if _, err := os.Stat(filepath.Join(b, "beta.md")); !os.IsNotExist(err) || git("status", "--porcelain") != "" {
		t.Fatal("exact replay, preview or failed approval partially applied local work")
	}
	store, err := managedread.Open(t.Context(), b)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := advisorylock.TryAcquire(syncstate.OperationLockPath(store.Repository().CommonGitDir), "test")
	if err != nil {
		t.Fatal(err)
	}
	err = stage(plan.SHA256)
	if releaseErr := lock.Release(); releaseErr != nil || !errors.Is(err, advisorylock.ErrBusy) {
		t.Fatalf("operation lock: %v, %v", err, releaseErr)
	}

	// A non-cooperating editor writes after the journal was captured. The
	// precondition must fail without replacing either of the two new images.
	editor := pullflow.New(nil)
	path := filepath.Join(b, "alpha.md")
	editor.Fault = func(phase pullflow.Phase) error {
		if phase != pullflow.PhaseTransitionPublished {
			return nil
		}
		if err := os.WriteFile(path, []byte("staged edit\n"), 0644); err != nil {
			return err
		}
		git("add", "alpha.md")
		return os.WriteFile(path, []byte("working edit\n"), 0644)
	}
	_, err = editor.ResolveCatalogs(t.Context(), store, plan.SHA256)
	if !errors.Is(err, pullflow.ErrDraftChanged) || git("show", ":alpha.md") != "staged edit\n" ||
		string(read(t, path)) != "working edit\n" || git("rev-parse", "HEAD") != private {
		t.Fatalf("concurrent edits were not protected: %v", err)
	}
	if err := stage(plan.SHA256); !errors.Is(err, pullflow.ErrDraftChanged) {
		t.Fatalf("stage with pre-existing edits: %v", err)
	}
	if err := os.WriteFile(path, alpha, 0644); err != nil {
		t.Fatal(err)
	}
	git("add", "alpha.md")
	if err := stage(plan.SHA256); err != nil {
		t.Fatal(err)
	}
	if git("rev-parse", "HEAD") != private || git("rev-parse", "main") != original ||
		git("diff", "--cached", "--name-only") != "README.md\nbeta.md\n" || git("diff", "--name-only") != "" ||
		!bytes.Equal(beta, read(t, filepath.Join(b, "beta.md"))) {
		t.Fatal("stage changed refs or published the wrong draft")
	}
	engram(0, "--store", b, "check", "--staged")
	engram(0, "--store", b, "pull", "--continue")
	engram(0, "--store", b, "check", "--history")
	if !bytes.Equal(alpha, read(t, filepath.Join(b, "alpha.md"))) || !bytes.Equal(later, read(t, filepath.Join(b, "beta.md"))) ||
		!bytes.Contains(read(t, filepath.Join(b, "README.md")), []byte(plan.Catalogs["README.md"])) ||
		git("status", "--porcelain") != "" || git("rev-parse", "HEAD^^") != private || git("symbolic-ref", "HEAD") != "refs/heads/main\n" {
		t.Fatal("resolution did not preserve both notes, the proposed catalog and a clean linear history")
	}
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
