//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/encrypted/controller"
	"github.com/ontopix/engram/internal/encrypted/keyfile"
	"github.com/ontopix/engram/internal/encrypted/plainblock"
	"github.com/ontopix/engram/internal/hookexec"
	"github.com/ontopix/engram/internal/hooks"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/managedwrite"
	"github.com/ontopix/engram/internal/pullflow"
	"github.com/ontopix/engram/internal/testpath"
)

// markedClone is an encrypted clone whose transport is never reachable. With
// interrupted, a fast-forward died after the worktree phase and a git status
// then refreshed the index, as in the original incident.
func markedClone(t *testing.T, interrupted bool) (string, *cli.App) {
	t.Helper()
	root, app := blockFixture(t)
	installManagedGuard(t, root)
	if err := os.WriteFile(filepath.Join(root, ".git", "info", "exclude"), []byte(".engram/cache/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := plainblock.Mark(t.Context(), root, blockID); err != nil {
		t.Fatal(err)
	}
	if interrupted {
		interruptPull(t, root)
		managedGit(t, root, "remote", "remove", "origin")
	}
	t.Setenv("ENGRAM_STATE_DIR", filepath.Join(t.TempDir(), "state"))
	t.Setenv("ENGRAM_PRIVATE_KEY", "")
	check := trapNetworkGit(t)
	t.Cleanup(check)
	return root, app
}

// interruptPull adds an origin with one more commit, and leaves the clone as
// a fast-forward that died after the worktree phase, with a refreshed index.
func interruptPull(t *testing.T, root string) {
	t.Helper()
	dir := t.TempDir()
	remote, writer := filepath.Join(dir, "remote.git"), filepath.Join(dir, "writer")
	gitOutside(t, "clone", "--bare", root, remote)
	gitOutside(t, "clone", testpath.FileURL(remote), writer)
	appendFile(t, filepath.Join(writer, "topics", "why-files.md"), "\nIncoming.\n")
	managedGit(t, writer, "-c", "user.name=G", "-c", "user.email=g@example.test", "-c", "commit.gpgsign=false", "commit", "-am", "incoming")
	managedGit(t, writer, "push", "origin", "main")
	managedGit(t, root, "remote", "add", "origin", testpath.FileURL(remote))
	registry, err := hooks.NewRegistry(filepath.Join(dir, "trust.json"))
	if err != nil {
		t.Fatal(err)
	}
	puller := pullflow.New(managedwrite.New(hookexec.New(registry)))
	puller.Fault = func(phase pullflow.Phase) error {
		if phase == pullflow.PhaseWorktreeUpdated {
			return errors.New("process died")
		}
		return nil
	}
	store, err := managedread.Open(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := puller.Pull(t.Context(), store, "origin", "main"); !errors.Is(err, pullflow.ErrRecovery) {
		t.Fatalf("pull was not interrupted: %v", err)
	}
	before := readFileForTest(t, filepath.Join(root, ".git", "index"))
	when := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(root, "README.md"), when, when); err != nil {
		t.Fatal(err)
	}
	managedGit(t, root, "status")
	if bytes.Equal(before, readFileForTest(t, filepath.Join(root, ".git", "index"))) {
		t.Fatal("index was not refreshed")
	}
}

func pullJournal(root string) string {
	return filepath.Join(root, ".git", "engram", "replay", "transition-v1.json")
}

func recoveryKey(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data, err := keyfile.Encode(keyfile.Material{Identity: []byte("AGE-SECRET-KEY-PQ-1" + strings.Repeat("Q", 58)), WriterSeed: bytes.Repeat([]byte{7}, 32)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, "member.key")
	if err := keyfile.Write(name, data, false); err != nil {
		t.Fatal(err)
	}
	return name
}

// transportStub answers for the encrypted transport and counts its calls.
func transportStub(t *testing.T, state string, err error) *int {
	t.Helper()
	calls := 0
	previous := runController
	t.Cleanup(func() { runController = previous })
	runController = func(_ context.Context, req controller.Request, _ *keyfile.Material) (controller.Result, error) {
		if req.Action != "encrypted.recover" {
			t.Errorf("unexpected transport action %s", req.Action)
		}
		calls++
		return controller.Result{Profile: "engram-scoped/v1", State: state}, err
	}
	return &calls
}

func runArguments(t *testing.T, app *cli.App, arguments ...string) wireEnvelope {
	t.Helper()
	var stdout, stderr bytes.Buffer
	status := app.Run(t.Context(), append(arguments, "--format", "json"), &stdout, &stderr)
	var envelope wireEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil || stderr.Len() != 0 || status != envelope.ExitStatus {
		t.Fatalf("%v: %q %q %v", arguments, stdout.String(), stderr.String(), err)
	}
	return envelope
}

func assertRecovered(t *testing.T, root string, got wireEnvelope, needed bool) map[string]any {
	t.Helper()
	if got.Outcome != cli.OutcomeOK {
		t.Fatalf("recovery = %v %s", got.Error, got.Result)
	}
	result := decodeObject(t, got.Result)
	recovery, _ := result["recovery"].(map[string]any)
	if result["transport"] != "encrypted" || recovery["requested"] != true || recovery["needed"] != needed || recovery["performed"] != needed {
		t.Fatalf("result = %s", got.Result)
	}
	if _, err := os.Lstat(pullJournal(root)); !os.IsNotExist(err) {
		t.Fatalf("journal remains: %v", err)
	}
	if status := managedGit(t, root, "status", "--porcelain=v1"); status != "" {
		t.Fatalf("status = %q", status)
	}
	return result
}

func TestEncryptedRecoverRepairsLocalStateWithoutKeyFromAnySelection(t *testing.T) {
	for _, form := range []string{"inside", "store", "path", "path from another clone"} {
		t.Run(form, func(t *testing.T) {
			root, app := markedClone(t, true)
			elsewhere := t.TempDir()
			if form == "path from another clone" {
				elsewhere, _ = markedClone(t, false)
			}
			t.Chdir(elsewhere)
			arguments := []string{"doctor", "--recover"}
			switch form {
			case "inside":
				t.Chdir(filepath.Join(root, "topics"))
			case "store":
				arguments = append([]string{"--store", root}, arguments...)
			default:
				arguments = append(arguments, root)
			}
			result := assertRecovered(t, root, runArguments(t, app, arguments...), true)
			if _, present := result["encryption"]; present {
				t.Fatal("claimed a transport state without a key")
			}
			assertRecovered(t, root, runArguments(t, app, arguments...), false)
		})
	}
}

func TestEncryptedRecoverCombinesLocalAndTransport(t *testing.T) {
	for _, test := range []struct {
		name  string
		local bool
		state string
	}{{"none", false, "idle"}, {"local", true, "idle"}, {"transport", false, "confirmed"}, {"both", true, "confirmed"}} {
		t.Run(test.name, func(t *testing.T) {
			root, app := markedClone(t, test.local)
			calls := transportStub(t, test.state, nil)
			result := assertRecovered(t, root, runApp(t, app, root, "doctor", "--recover", "--private-key", recoveryKey(t)), test.local)
			encryption, _ := result["encryption"].(map[string]any)
			if *calls != 1 || encryption["state"] != test.state {
				t.Fatalf("transport calls=%d result=%v", *calls, encryption)
			}
		})
	}
}

func TestEncryptedRecoverReportsTransportFailureAfterLocalRepair(t *testing.T) {
	for _, local := range []bool{false, true} {
		t.Run(fmt.Sprintf("local=%t", local), func(t *testing.T) {
			root, app := markedClone(t, local)
			transportStub(t, "", controller.ErrPending)
			got := runApp(t, app, root, "doctor", "--recover", "--private-key", recoveryKey(t))
			if got.Outcome != cli.OutcomeError || got.Error.Kind != cli.ErrorConflict ||
				strings.HasPrefix(got.Error.Message, "local recovery completed") != local {
				t.Fatalf("local=%t error=%#v", local, got.Error)
			}
			if result := decodeObject(t, got.Result); local != (result["durable"] == true) {
				t.Fatalf("effects = %s", got.Result)
			}
			if _, err := os.Lstat(pullJournal(root)); !os.IsNotExist(err) {
				t.Fatal("local recovery was not performed first")
			}
		})
	}
}

func TestEncryptedRecoverNeverSucceedsWithLocalRecoveryPending(t *testing.T) {
	for name, damage := range map[string]func(*testing.T, string){
		"staged edit": func(t *testing.T, root string) {
			appendFile(t, filepath.Join(root, "README.md"), "\nLater edit.\n")
			managedGit(t, root, "add", "README.md")
		},
		"unreadable journal": func(t *testing.T, root string) {
			if err := os.WriteFile(pullJournal(root), []byte("{}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			root, app := markedClone(t, true)
			damage(t, root)
			calls := transportStub(t, "idle", nil)
			before := readFileForTest(t, filepath.Join(root, ".git", "index"))
			got := runApp(t, app, root, "doctor", "--recover", "--private-key", recoveryKey(t))
			if got.Outcome == cli.OutcomeOK || *calls != 0 {
				t.Fatalf("outcome=%s transport calls=%d", got.Outcome, *calls)
			}
			if _, err := os.Lstat(pullJournal(root)); err != nil || !bytes.Equal(before, readFileForTest(t, filepath.Join(root, ".git", "index"))) {
				t.Fatalf("refused recovery changed local state: %v", err)
			}
		})
	}
}

// A pull does not finish an interrupted transition on its own, and a marked
// clone still never reaches the plaintext transport.
func TestEncryptedPullLeavesRecoveryExplicit(t *testing.T) {
	root, app := markedClone(t, true)
	before := readFileForTest(t, pullJournal(root))
	got := runApp(t, app, root, "pull")
	if got.Outcome != cli.OutcomeError || got.Error.Kind != cli.ErrorTrust || !bytes.Equal(before, readFileForTest(t, pullJournal(root))) {
		t.Fatalf("pull = %#v", got)
	}
}

func TestEncryptedErrorsKeepKindAndNameRemedy(t *testing.T) {
	for _, base := range []error{controller.ErrConflict, controller.ErrPending} {
		got := controllerError(base)
		if got.Error.Kind != cli.ErrorConflict || got.Error.Message != base.Error() {
			t.Fatalf("generic error changed: %#v", got.Error)
		}
	}
	lines := encryptedLines(controller.Result{State: "bound", Queue: &controller.QueueStatus{State: "blocked", Reason: "checkpoint", Remedy: "engram pull"}})
	if strings.Join(lines, "\n") != "bound\nqueue blocked\nreason checkpoint\nremedy engram pull" {
		t.Fatalf("lines = %q", lines)
	}
}

// referenceApp has the handlers in the order of the executable. blockFixture
// puts the plaintext veto above the transport router.
func referenceApp(t *testing.T) *cli.App {
	t.Helper()
	app := cli.NewApp()
	RegisterReferenceAt(app, filepath.Join(t.TempDir(), "trust.json"))
	return app
}

func TestSyncRecoverRepairsBeforeSynchronizing(t *testing.T) {
	root, _ := blockFixture(t)
	installManagedGuard(t, root)
	interruptPull(t, root)
	app := referenceApp(t)

	if got := runApp(t, app, root, "sync", "origin", "main"); got.Error == nil || got.Error.Kind != cli.ErrorConflict {
		t.Fatalf("plain sync = %#v", got)
	}
	if _, err := os.Lstat(pullJournal(root)); err != nil {
		t.Fatalf("plain sync touched the journal: %v", err)
	}
	for _, performed := range []bool{true, false} {
		got := runApp(t, app, root, "sync", "origin", "main", "--recover")
		result := decodeObject(t, got.Result)
		recovery, _ := result["recovery"].(map[string]any)
		if got.Outcome != cli.OutcomeOK || result["state"] != "up-to-date" || recovery["needed"] != performed || recovery["performed"] != performed {
			t.Fatalf("sync --recover = %v %s", got.Error, got.Result)
		}
	}
	if result := decodeObject(t, runApp(t, app, root, "sync", "origin", "main").Result); result["recovery"] != nil {
		t.Fatalf("plain sync gained a member: %v", result)
	}
}

func TestSyncRecoverKeepsTheRepairVisibleWhenSyncFails(t *testing.T) {
	root, _ := blockFixture(t)
	installManagedGuard(t, root)
	interruptPull(t, root)
	app := referenceApp(t)
	got := runApp(t, app, root, "sync", "missing", "main", "--recover")
	if got.Outcome != cli.OutcomeError || !strings.HasPrefix(got.Error.Message, "local recovery completed; ") || decodeObject(t, got.Result)["durable"] != true {
		t.Fatalf("sync = %#v %s", got.Error, got.Result)
	}
}

func TestSyncRecoverStopsWhileRecoveryIsPending(t *testing.T) {
	root, _ := markedClone(t, true)
	app := referenceApp(t)
	appendFile(t, filepath.Join(root, "README.md"), "\nLater edit.\n")
	managedGit(t, root, "add", "README.md")
	calls := transportStub(t, "idle", nil)
	got := runApp(t, app, root, "sync", "--recover", "--private-key", recoveryKey(t))
	if got.Outcome != cli.OutcomeError || got.Error.Kind != cli.ErrorConflict || *calls != 0 {
		t.Fatalf("sync = %#v after %d transport calls", got, *calls)
	}
	if _, err := os.Lstat(pullJournal(root)); err != nil {
		t.Fatalf("journal: %v", err)
	}
}

func TestEncryptedSyncRecoverOpensTheKeyOnce(t *testing.T) {
	root, _ := markedClone(t, true)
	app := referenceApp(t)
	if got := runApp(t, app, root, "sync", "--recover"); got.Error == nil || got.Error.Kind != cli.ErrorTrust {
		t.Fatalf("without a key = %#v", got)
	}
	if _, err := os.Lstat(pullJournal(root)); err != nil {
		t.Fatalf("a refused sync changed the clone: %v", err)
	}

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := keyfile.Encode(keyfile.Material{Identity: []byte("AGE-SECRET-KEY-PQ-1" + strings.Repeat("Q", 58)), WriterSeed: bytes.Repeat([]byte{7}, 32)}, []byte("synthetic password"))
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, "sealed.key")
	if err := keyfile.Write(name, sealed, false); err != nil {
		t.Fatal(err)
	}
	var actions []string
	previous := runController
	t.Cleanup(func() { runController = previous })
	runController = func(_ context.Context, req controller.Request, m *keyfile.Material) (controller.Result, error) {
		if _, err := os.Lstat(pullJournal(root)); !os.IsNotExist(err) || !bytes.Equal(m.WriterSeed, bytes.Repeat([]byte{7}, 32)) {
			t.Errorf("%s ran before the local repair or without its key", req.Action)
		}
		actions = append(actions, req.Action)
		return controller.Result{Profile: "engram-scoped/v1", State: "idle"}, nil
	}
	app.Stdin = strings.NewReader("synthetic password\n")
	got := runApp(t, app, root, "sync", "--recover", "--private-key", name, "--private-key-password-file", "-")
	recovery, _ := decodeObject(t, got.Result)["recovery"].(map[string]any)
	if got.Outcome != cli.OutcomeOK || recovery["performed"] != true || strings.Join(actions, " ") != "encrypted.recover encrypted.sync" {
		t.Fatalf("sync = %v %s, actions %v", got.Error, got.Result, actions)
	}
}
