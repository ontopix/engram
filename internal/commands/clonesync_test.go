package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/advisorylock"
	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/clonesync"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/hookexec"
	"github.com/ontopix/engram/internal/hooks"
	"github.com/ontopix/engram/internal/journal"
	"github.com/ontopix/engram/internal/managedwrite"
	"github.com/ontopix/engram/internal/syncgrant"
	"github.com/ontopix/engram/internal/syncstate"
	"github.com/ontopix/engram/internal/testpath"
)

// syncPair is two managed clones of one bare remote, as two agents on two
// machines would have.
type syncPair struct {
	a, b     string
	remote   string
	registry string
}

func newSyncPair(t *testing.T) syncPair {
	t.Helper()
	a := managedFixture(t)
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	gitOutside(t, "init", "--bare", "--initial-branch=main", remote)
	location := testpath.FileURL(remote)
	managedGit(t, a, "remote", "add", "origin", location)
	managedGit(t, a, "config", "branch.main.remote", "origin")
	managedGit(t, a, "config", "branch.main.merge", "refs/heads/main")
	managedGit(t, a, "push", "--no-verify", "origin", "main")
	b := filepath.Join(root, "b")
	gitOutside(t, "clone", location, b)
	managedGit(t, b, "config", "user.name", "Grace")
	managedGit(t, b, "config", "user.email", "grace@example.test")
	managedGit(t, b, "config", "commit.gpgsign", "false")
	installManagedGuard(t, a)
	installManagedGuard(t, b)
	return syncPair{a: a, b: b, remote: remote, registry: filepath.Join(root, "config", "hook-trust-v1.json")}
}

func gitOutside(t *testing.T, arguments ...string) {
	t.Helper()
	command := exec.Command("git", arguments...)
	command.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(arguments, " "), err, output)
	}
}

func (p syncPair) remoteTip(t *testing.T) string {
	t.Helper()
	return strings.TrimSpace(managedGit(t, p.remote, "rev-parse", "refs/heads/main"))
}

// syncApp mirrors RegisterReferenceAt with a configurable synchronizer.
func syncApp(t *testing.T, registry string, configure func(*clonesync.Syncer)) *cli.App {
	t.Helper()
	app := cli.NewApp()
	registerReferenceBase(app)
	RegisterHooksAt(app, registry)
	RegisterInitializationAt(app, registry)
	RegisterAcceptanceAt(app, registry)
	RegisterPullAt(app, registry)
	trust, err := hooks.NewRegistry(registry)
	if err != nil {
		t.Fatal(err)
	}
	grants, err := syncgrant.New(filepath.Join(filepath.Dir(registry), syncgrant.FileName))
	if err != nil {
		t.Fatal(err)
	}
	syncer := clonesync.New(managedwrite.New(hookexec.New(trust)))
	syncer.Backoff = func(int) time.Duration { return 0 }
	if configure != nil {
		configure(syncer)
	}
	registerClonesyncWith(app, syncer, grants)
	RegisterDoctorWith(app, nil, NewSyncGrantInspector(registry))
	RegisterOperationLease(app)
	return app
}

func runApp(t *testing.T, app *cli.App, root string, arguments ...string) wireEnvelope {
	t.Helper()
	arguments = append([]string{"--store", root}, arguments...)
	arguments = append(arguments, "--format", "json")
	var stdout, stderr bytes.Buffer
	status := app.Run(context.Background(), arguments, &stdout, &stderr)
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q", stderr.String())
	}
	var envelope wireEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatalf("decode %q: %v", stdout.String(), err)
	}
	if status != envelope.ExitStatus {
		t.Fatalf("process status=%d envelope=%d", status, envelope.ExitStatus)
	}
	return envelope
}

// commitChange stages one appended line in name and accepts it.
func commitChange(t *testing.T, app *cli.App, root, name, line string, extra ...string) wireEnvelope {
	t.Helper()
	appendFile(t, filepath.Join(root, filepath.FromSlash(name)), "\n"+line+"\n")
	managedGit(t, root, "add", name)
	return runApp(t, app, root, append([]string{"commit", "-m", line}, extra...)...)
}

func head(t *testing.T, root string) string {
	t.Helper()
	return strings.TrimSpace(managedGit(t, root, "rev-parse", "HEAD"))
}

func syncStop(t *testing.T, envelope wireEnvelope) (map[string]any, map[string]any) {
	t.Helper()
	result := decodeObject(t, envelope.Result)
	stop, _ := result["stop"].(map[string]any)
	if stop == nil {
		t.Fatalf("result has no stop: %#v", result)
	}
	return result, stop
}

func TestSyncFastForwardPublishesAndIntegrates(t *testing.T) {
	pair := newSyncPair(t)
	app := syncApp(t, pair.registry, nil)

	committed := commitChange(t, app, pair.a, "topics/why-files.md", "A writes.")
	assertEnvelope(t, committed, "commit", cli.OutcomeOK, 0)
	if result := decodeObject(t, committed.Result); result["sync"] != nil {
		t.Fatalf("commit without grant or flag synchronized: %#v", result["sync"])
	}

	synced := runApp(t, app, pair.a, "sync")
	assertEnvelope(t, synced, "sync", cli.OutcomeOK, 0)
	result := decodeObject(t, synced.Result)
	if result["state"] != "synced" || result["published"] != float64(1) || result["attempts"] != float64(1) || result["stop"] != nil {
		t.Fatalf("sync = %#v", result)
	}
	if pair.remoteTip(t) != head(t, pair.a) {
		t.Fatal("remote does not name the local accepted tip")
	}

	again := runApp(t, app, pair.a, "sync")
	assertEnvelope(t, again, "sync", cli.OutcomeOK, 0)
	if state := decodeObject(t, again.Result)["state"]; state != "up-to-date" {
		t.Fatalf("second sync state = %v", state)
	}

	integrated := runApp(t, app, pair.b, "sync", "origin", "main")
	assertEnvelope(t, integrated, "sync", cli.OutcomeOK, 0)
	result = decodeObject(t, integrated.Result)
	if result["state"] != "synced" || result["published"] != float64(0) || head(t, pair.b) != head(t, pair.a) {
		t.Fatalf("integrating sync = %#v", result)
	}

	status := runApp(t, app, pair.b, "status")
	upstream, _ := decodeObject(t, status.Result)["upstream"].(map[string]any)
	if upstream == nil || upstream["ahead"] != float64(0) || upstream["behind"] != float64(0) || upstream["integrated_at"] == nil {
		t.Fatalf("status upstream = %#v", upstream)
	}
}

func TestSyncRetriesAfterAConcurrentPush(t *testing.T) {
	pair := newSyncPair(t)
	other := syncApp(t, pair.registry, nil)
	assertEnvelope(t, commitChange(t, other, pair.b, "topics/derived-state.md", "B writes."), "commit", cli.OutcomeOK, 0)

	raced := false
	app := syncApp(t, pair.registry, func(syncer *clonesync.Syncer) {
		syncer.BeforePublish = func(attempt int) {
			if attempt == 1 {
				raced = true
				assertEnvelope(t, runApp(t, other, pair.b, "sync"), "sync", cli.OutcomeOK, 0)
			}
		}
	})
	assertEnvelope(t, commitChange(t, app, pair.a, "topics/why-files.md", "A writes."), "commit", cli.OutcomeOK, 0)
	synced := runApp(t, app, pair.a, "sync")
	assertEnvelope(t, synced, "sync", cli.OutcomeOK, 0)
	result := decodeObject(t, synced.Result)
	if !raced || result["state"] != "synced" || result["attempts"] != float64(2) || result["replayed"] != float64(1) {
		t.Fatalf("sync after race = %#v", result)
	}
	if pair.remoteTip(t) != head(t, pair.a) {
		t.Fatal("remote does not name the replayed local tip")
	}
	parent := strings.TrimSpace(managedGit(t, pair.a, "rev-parse", "HEAD~1"))
	if parent != head(t, pair.b) {
		t.Fatalf("local commit was not replayed onto the concurrent push")
	}
	check := runApp(t, app, pair.a, "check", "--history")
	assertEnvelope(t, check, "check", cli.OutcomeOK, 0)
}

func TestSyncExhaustsBoundedAttempts(t *testing.T) {
	pair := newSyncPair(t)
	other := syncApp(t, pair.registry, nil)
	app := syncApp(t, pair.registry, func(syncer *clonesync.Syncer) {
		syncer.BeforePublish = func(attempt int) {
			line := "B races " + string(rune('0'+attempt)) + "."
			assertEnvelope(t, commitChange(t, other, pair.b, "topics/derived-state.md", line), "commit", cli.OutcomeOK, 0)
			assertEnvelope(t, runApp(t, other, pair.b, "sync"), "sync", cli.OutcomeOK, 0)
		}
	})
	assertEnvelope(t, commitChange(t, app, pair.a, "topics/why-files.md", "A writes."), "commit", cli.OutcomeOK, 0)
	exhausted := runApp(t, app, pair.a, "sync", "--max-attempts", "2")
	assertEnvelope(t, exhausted, "sync", cli.OutcomeError, 2)
	if exhausted.Error == nil || exhausted.Error.Kind != cli.ErrorConcurrency || exhausted.Error.Reason != "retries-exhausted" {
		t.Fatalf("error = %#v", exhausted.Error)
	}
	// Replay re-accepts the local change on a new commit; the change itself,
	// not a commit id or message, is what must survive.
	if strings.Contains(managedGit(t, pair.remote, "show", "main:topics/why-files.md"), "A writes.") {
		t.Fatal("the local change was published")
	}
	if !strings.Contains(managedGit(t, pair.a, "show", "HEAD:topics/why-files.md"), "A writes.") {
		t.Fatal("the local change was lost")
	}
}

func TestSyncConflictAbortsToACleanCloneAndPushesNothing(t *testing.T) {
	pair := newSyncPair(t)
	app := syncApp(t, pair.registry, nil)
	assertEnvelope(t, commitChange(t, app, pair.b, "topics/why-files.md", "B edits."), "commit", cli.OutcomeOK, 0)
	assertEnvelope(t, runApp(t, app, pair.b, "sync"), "sync", cli.OutcomeOK, 0)
	remoteBefore := pair.remoteTip(t)
	assertEnvelope(t, commitChange(t, app, pair.a, "topics/why-files.md", "A edits."), "commit", cli.OutcomeOK, 0)
	localBefore := head(t, pair.a)

	conflict := runApp(t, app, pair.a, "sync")
	assertEnvelope(t, conflict, "sync", cli.OutcomeIssues, 1)
	result, stop := syncStop(t, conflict)
	if result["state"] != "conflict" || stop["cause"] != "content" || stop["replay"] != "aborted" {
		t.Fatalf("conflict = %#v", result)
	}
	if paths := stop["paths"].([]any); len(paths) != 1 || paths[0] != "topics/why-files.md" {
		t.Fatalf("paths = %#v", stop["paths"])
	}
	if stop["local_tip"] != localBefore || stop["remote_tip"] != remoteBefore {
		t.Fatalf("tips = %v %v", stop["local_tip"], stop["remote_tip"])
	}
	source, _ := stop["source"].(map[string]any)
	if source == nil || source["id"] != localBefore || source["message"] == "" {
		t.Fatalf("source = %#v", stop["source"])
	}
	if next := stop["next"].([]any); len(next) == 0 {
		t.Fatal("no next commands")
	}

	if head(t, pair.a) != localBefore || pair.remoteTip(t) != remoteBefore {
		t.Fatal("conflict moved the local or remote branch")
	}
	status := decodeObject(t, runApp(t, app, pair.a, "status").Result)
	if status["mode"] != "normal" || len(status["staged"].([]any)) != 0 || len(status["unstaged"].([]any)) != 0 {
		t.Fatalf("status after abort = %#v", status)
	}
	if strings.TrimSpace(managedGit(t, pair.a, "status", "--porcelain")) != "" {
		t.Fatal("working tree is not clean")
	}
}

func TestSyncKeepReplayLeavesResolutionInPlace(t *testing.T) {
	pair := newSyncPair(t)
	app := syncApp(t, pair.registry, nil)
	assertEnvelope(t, commitChange(t, app, pair.b, "topics/why-files.md", "B edits."), "commit", cli.OutcomeOK, 0)
	assertEnvelope(t, runApp(t, app, pair.b, "sync"), "sync", cli.OutcomeOK, 0)
	assertEnvelope(t, commitChange(t, app, pair.a, "topics/why-files.md", "A edits."), "commit", cli.OutcomeOK, 0)

	kept := runApp(t, app, pair.a, "sync", "--keep-replay")
	assertEnvelope(t, kept, "sync", cli.OutcomeIssues, 1)
	_, stop := syncStop(t, kept)
	if stop["replay"] != "retained" || !strings.Contains(strings.Join(anyStrings(stop["next"]), "\n"), "engram pull --continue") || !strings.Contains(stop["hint"].(string), "engram pull --abort") {
		t.Fatalf("stop = %#v", stop)
	}
	if status := decodeObject(t, runApp(t, app, pair.a, "status").Result); status["mode"] != "pull-replay" {
		t.Fatalf("status = %#v", status)
	}
	assertEnvelope(t, runApp(t, app, pair.a, "pull", "--abort"), "pull", cli.OutcomeOK, 0)
}

func anyStrings(value any) []string {
	items, _ := value.([]any)
	result := make([]string, 0, len(items))
	for _, item := range items {
		text, _ := item.(string)
		result = append(result, text)
	}
	return result
}

func TestSyncFailsFastWhenTheCloneIsBusy(t *testing.T) {
	pair := newSyncPair(t)
	app := syncApp(t, pair.registry, nil)
	repository, err := gitraw.Discover(context.Background(), pair.a)
	if err != nil {
		t.Fatal(err)
	}
	held, err := advisorylock.TryAcquire(syncstate.OperationLockPath(repository.CommonGitDir), "test holder")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()

	busy := runApp(t, app, pair.a, "sync", "--lock-timeout", "50ms")
	assertEnvelope(t, busy, "sync", cli.OutcomeError, 2)
	if busy.Error == nil || busy.Error.Kind != cli.ErrorConcurrency || busy.Error.Reason != "lock-busy" || !strings.Contains(busy.Error.Message, "test holder") {
		t.Fatalf("error = %#v", busy.Error)
	}
	doctorResult := decodeObject(t, runApp(t, app, pair.a, "doctor").Result)
	row := doctorRow(t, doctorResult, "sync.lock")
	if row["status"] != "ok" || !strings.Contains(row["detail"].(string), "test holder") {
		t.Fatalf("sync.lock = %#v", row)
	}

	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	assertEnvelope(t, runApp(t, app, pair.a, "sync"), "sync", cli.OutcomeOK, 0)
}

func doctorRow(t *testing.T, result map[string]any, name string) map[string]any {
	t.Helper()
	for _, item := range result["checks"].([]any) {
		row := item.(map[string]any)
		if row["name"] == name {
			return row
		}
	}
	t.Fatalf("doctor has no %s row", name)
	return nil
}

func TestGrantMakesCommitSynchronizeAndNoSyncSuppressesIt(t *testing.T) {
	pair := newSyncPair(t)
	app := syncApp(t, pair.registry, nil)

	granted := runApp(t, app, pair.a, "config", "sync", "grant", "--max-attempts", "4")
	assertEnvelope(t, granted, "config.sync.grant", cli.OutcomeOK, 0)
	shown := decodeObject(t, runApp(t, app, pair.a, "config", "sync", "show").Result)
	if shown["status"] != "active" {
		t.Fatalf("show = %#v", shown)
	}

	automatic := commitChange(t, app, pair.a, "topics/why-files.md", "A writes.")
	assertEnvelope(t, automatic, "commit", cli.OutcomeOK, 0)
	report, _ := decodeObject(t, automatic.Result)["sync"].(map[string]any)
	if report == nil || report["trigger"] != "grant" || report["outcome"] != "ok" || pair.remoteTip(t) != head(t, pair.a) {
		t.Fatalf("commit sync = %#v", report)
	}

	suppressed := commitChange(t, app, pair.a, "topics/why-files.md", "A writes again.", "--no-sync")
	assertEnvelope(t, suppressed, "commit", cli.OutcomeOK, 0)
	if decodeObject(t, suppressed.Result)["sync"] != nil || pair.remoteTip(t) == head(t, pair.a) {
		t.Fatal("--no-sync synchronized")
	}
	upstream, _ := decodeObject(t, runApp(t, app, pair.a, "status").Result)["upstream"].(map[string]any)
	if upstream == nil || upstream["ahead"] != float64(1) || upstream["behind"] != float64(0) {
		t.Fatalf("upstream = %#v", upstream)
	}

	assertEnvelope(t, runApp(t, app, pair.a, "config", "sync", "revoke"), "config.sync.revoke", cli.OutcomeOK, 0)
	plain := commitChange(t, app, pair.a, "topics/why-files.md", "A writes a third time.")
	if decodeObject(t, plain.Result)["sync"] != nil {
		t.Fatal("revoked grant still synchronized")
	}
}

func TestGrantStaysOutsideTheStoreAndLinkedWorktrees(t *testing.T) {
	pair := newSyncPair(t)
	app := syncApp(t, pair.registry, nil)
	assertEnvelope(t, runApp(t, app, pair.a, "config", "sync", "grant"), "config.sync.grant", cli.OutcomeOK, 0)
	if out := managedGit(t, pair.a, "status", "--porcelain", "--ignored"); strings.TrimSpace(out) != "" {
		t.Fatalf("grant wrote inside the clone: %q", out)
	}
	if out := managedGit(t, pair.a, "config", "--list", "--local"); strings.Contains(strings.ToLower(out), "engram") || strings.Contains(out, "sync") {
		t.Fatalf("grant wrote Git config: %q", out)
	}
	linked := filepath.Join(t.TempDir(), "linked")
	managedGit(t, pair.a, "worktree", "add", "-b", "side", linked)
	shown := decodeObject(t, runApp(t, app, linked, "config", "sync", "show").Result)
	if shown["status"] != "absent" {
		t.Fatalf("linked worktree inherited the grant: %#v", shown)
	}
}

func TestGrantedDestinationDriftFailsClosed(t *testing.T) {
	pair := newSyncPair(t)
	app := syncApp(t, pair.registry, nil)
	assertEnvelope(t, runApp(t, app, pair.a, "config", "sync", "grant"), "config.sync.grant", cli.OutcomeOK, 0)
	elsewhere := filepath.Join(t.TempDir(), "elsewhere.git")
	gitOutside(t, "clone", "--bare", pair.remote, elsewhere)
	managedGit(t, pair.a, "config", "remote.origin.url", testpath.FileURL(elsewhere))
	assertEnvelope(t, commitChange(t, app, pair.a, "topics/why-files.md", "A writes.", "--no-sync"), "commit", cli.OutcomeOK, 0)

	drifted := runApp(t, app, pair.a, "sync")
	assertEnvelope(t, drifted, "sync", cli.OutcomeError, 2)
	if drifted.Error == nil || drifted.Error.Reason != "destination-changed" {
		t.Fatalf("error = %#v", drifted.Error)
	}
	row := doctorRow(t, decodeObject(t, runApp(t, app, pair.a, "doctor").Result), "sync.grant")
	if row["status"] != "warning" || strings.Contains(row["detail"].(string), "elsewhere") {
		t.Fatalf("sync.grant = %#v", row)
	}
	if strings.Contains(managedGit(t, elsewhere, "log", "--format=%s", "main"), "A writes.") {
		t.Fatal("published to an ungranted destination")
	}
}

func TestSyncRefusesASplitDestination(t *testing.T) {
	pair := newSyncPair(t)
	app := syncApp(t, pair.registry, nil)
	elsewhere := filepath.Join(t.TempDir(), "elsewhere.git")
	gitOutside(t, "clone", "--bare", pair.remote, elsewhere)
	managedGit(t, pair.a, "config", "remote.origin.pushurl", testpath.FileURL(elsewhere))
	split := runApp(t, app, pair.a, "sync")
	assertEnvelope(t, split, "sync", cli.OutcomeError, 2)
	if split.Error == nil || split.Error.Reason != "split-destination" {
		t.Fatalf("error = %#v", split.Error)
	}
	granted := runApp(t, app, pair.a, "config", "sync", "grant")
	assertEnvelope(t, granted, "config.sync.grant", cli.OutcomeError, 2)
}

func TestCommitKeepsItsAcceptanceWhenSyncFails(t *testing.T) {
	pair := newSyncPair(t)
	app := syncApp(t, pair.registry, nil)
	if err := os.Rename(pair.remote, pair.remote+".away"); err != nil {
		t.Fatal(err)
	}
	before := head(t, pair.a)
	committed := commitChange(t, app, pair.a, "topics/why-files.md", "A writes offline.", "--sync")
	assertEnvelope(t, committed, "commit", cli.OutcomeIssues, 1)
	result := decodeObject(t, committed.Result)
	report, _ := result["sync"].(map[string]any)
	if result["created"] != true || report == nil || report["trigger"] != "flag" || report["outcome"] != "error" || report["error"] == nil {
		t.Fatalf("commit = %#v", result)
	}
	if head(t, pair.a) == before {
		t.Fatal("the accepted commit was lost")
	}
}

func TestPullIfStaleSkipsTheNetworkAfterARecentIntegration(t *testing.T) {
	pair := newSyncPair(t)
	app := syncApp(t, pair.registry, nil)
	assertEnvelope(t, runApp(t, app, pair.a, "pull"), "pull", cli.OutcomeOK, 0)
	if err := os.Rename(pair.remote, pair.remote+".away"); err != nil {
		t.Fatal(err)
	}
	fresh := runApp(t, app, pair.a, "pull", "--if-stale", "1h")
	assertEnvelope(t, fresh, "pull", cli.OutcomeOK, 0)
	if state := decodeObject(t, fresh.Result)["state"]; state != "fresh" {
		t.Fatalf("state = %v", state)
	}
	stale := runApp(t, app, pair.a, "pull", "--if-stale", "1ms")
	assertEnvelope(t, stale, "pull", cli.OutcomeError, 2)
	if stale.Error == nil || stale.Error.Kind != cli.ErrorNetwork {
		t.Fatalf("stale pull error = %#v", stale.Error)
	}
}

func TestSyncNeverRecreatesARemoteBranchDeletedMeanwhile(t *testing.T) {
	pair := newSyncPair(t)
	app := syncApp(t, pair.registry, func(syncer *clonesync.Syncer) {
		syncer.BeforePublish = func(int) {
			managedGit(t, pair.remote, "update-ref", "-d", "refs/heads/main")
		}
	})
	assertEnvelope(t, commitChange(t, app, pair.a, "topics/why-files.md", "A writes."), "commit", cli.OutcomeOK, 0)
	deleted := runApp(t, app, pair.a, "sync")
	assertEnvelope(t, deleted, "sync", cli.OutcomeIssues, 1)
	result, stop := syncStop(t, deleted)
	if result["state"] != "rejected" || stop["cause"] != "remote-deleted" {
		t.Fatalf("result = %#v", result)
	}
	if out := managedGit(t, pair.remote, "for-each-ref", "refs/heads/main"); strings.TrimSpace(out) != "" {
		t.Fatalf("the deleted branch was recreated: %q", out)
	}
}

func remoteRefs(t *testing.T, remote string) string {
	t.Helper()
	return managedGit(t, remote, "for-each-ref", "--format=%(refname) %(objectname)")
}

// TestSyncRefusesAnActiveReplayOnEveryPath covers the fast paths that skip
// pull: a private replay branch whose tip equals the remote, and a branch
// the remote does not have.
func TestSyncRefusesAnActiveReplayOnEveryPath(t *testing.T) {
	pair := newSyncPair(t)
	app := syncApp(t, pair.registry, nil)
	assertEnvelope(t, commitChange(t, app, pair.b, "topics/why-files.md", "B edits."), "commit", cli.OutcomeOK, 0)
	assertEnvelope(t, runApp(t, app, pair.b, "sync"), "sync", cli.OutcomeOK, 0)
	assertEnvelope(t, commitChange(t, app, pair.a, "topics/why-files.md", "A edits."), "commit", cli.OutcomeOK, 0)
	assertEnvelope(t, runApp(t, app, pair.a, "sync", "--keep-replay"), "sync", cli.OutcomeIssues, 1)
	if status := decodeObject(t, runApp(t, app, pair.a, "status").Result); status["mode"] != "pull-replay" {
		t.Fatalf("status = %#v", status)
	}
	before := remoteRefs(t, pair.remote)

	for _, arguments := range [][]string{{"sync", "origin", "main"}, {"sync", "origin"}, {"sync"}} {
		refused := runApp(t, app, pair.a, arguments...)
		assertEnvelope(t, refused, "sync", cli.OutcomeError, 2)
		if refused.Error == nil || refused.Error.Kind != cli.ErrorConflict {
			t.Fatalf("%v error = %#v", arguments, refused.Error)
		}
		if after := remoteRefs(t, pair.remote); after != before {
			t.Fatalf("%v changed remote refs:\nbefore %s\nafter %s", arguments, before, after)
		}
	}
	assertEnvelope(t, runApp(t, app, pair.a, "pull", "--abort"), "pull", cli.OutcomeOK, 0)
}

func TestSyncRefusesPendingManagedRecovery(t *testing.T) {
	pair := newSyncPair(t)
	app := syncApp(t, pair.registry, nil)
	assertEnvelope(t, commitChange(t, app, pair.a, "topics/why-files.md", "A writes."), "commit", cli.OutcomeOK, 0)
	repository, err := gitraw.Discover(context.Background(), pair.a)
	if err != nil {
		t.Fatal(err)
	}
	pending := journal.Path(repository.GitDir)
	if err := os.MkdirAll(filepath.Dir(pending), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pending, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := remoteRefs(t, pair.remote)
	blocked := runApp(t, app, pair.a, "shared", "--refresh")
	assertEnvelope(t, blocked, "shared", cli.OutcomeIndeterminate, 3)
	if view := decodeObject(t, blocked.Result); view["recovery"] != true || view["read_commit"] != nil || view["refreshed"] != false {
		t.Fatalf("shared during recovery = %#v", view)
	}
	refused := runApp(t, app, pair.a, "sync")
	assertEnvelope(t, refused, "sync", cli.OutcomeError, 2)
	if refused.Error == nil || refused.Error.Kind != cli.ErrorConflict || remoteRefs(t, pair.remote) != before {
		t.Fatalf("error = %#v", refused.Error)
	}
}

func TestGrantForANonUpstreamBranchSynchronizesOnlyThatBranch(t *testing.T) {
	pair := newSyncPair(t)
	app := syncApp(t, pair.registry, nil)
	managedGit(t, pair.a, "push", "--no-verify", "origin", "main:shared")
	mainBefore := strings.TrimSpace(managedGit(t, pair.remote, "rev-parse", "refs/heads/main"))
	assertEnvelope(t, runApp(t, app, pair.a, "config", "sync", "grant", "origin", "shared"), "config.sync.grant", cli.OutcomeOK, 0)
	if shown := decodeObject(t, runApp(t, app, pair.a, "config", "sync", "show").Result); shown["status"] != "active" {
		t.Fatalf("show = %#v", shown)
	}

	automatic := commitChange(t, app, pair.a, "topics/why-files.md", "A writes for shared.")
	assertEnvelope(t, automatic, "commit", cli.OutcomeOK, 0)
	report, _ := decodeObject(t, automatic.Result)["sync"].(map[string]any)
	if report == nil || report["outcome"] != "ok" {
		t.Fatalf("commit sync = %#v", report)
	}
	shared := strings.TrimSpace(managedGit(t, pair.remote, "rev-parse", "refs/heads/shared"))
	if shared != head(t, pair.a) || pair.remoteTip(t) != mainBefore {
		t.Fatalf("shared=%s main=%s local=%s", shared, pair.remoteTip(t), head(t, pair.a))
	}

	assertEnvelope(t, commitChange(t, app, pair.a, "topics/why-files.md", "A writes again.", "--no-sync"), "commit", cli.OutcomeOK, 0)
	bare := runApp(t, app, pair.a, "sync")
	assertEnvelope(t, bare, "sync", cli.OutcomeOK, 0)
	if result := decodeObject(t, bare.Result); result["remote_ref"] != "refs/heads/shared" || result["state"] != "synced" {
		t.Fatalf("bare sync = %#v", result)
	}
	if strings.TrimSpace(managedGit(t, pair.remote, "rev-parse", "refs/heads/shared")) != head(t, pair.a) || pair.remoteTip(t) != mainBefore {
		t.Fatal("bare sync advanced the wrong branch")
	}
}

func TestIfStaleRequiresTheIntegratedTipInTheCurrentBranch(t *testing.T) {
	pair := newSyncPair(t)
	app := syncApp(t, pair.registry, nil)
	side := filepath.Join(t.TempDir(), "side")
	managedGit(t, pair.a, "worktree", "add", "-b", "side", side, "main")
	r0 := head(t, side)

	assertEnvelope(t, commitChange(t, app, pair.b, "topics/derived-state.md", "R1."), "commit", cli.OutcomeOK, 0)
	assertEnvelope(t, runApp(t, app, pair.b, "sync"), "sync", cli.OutcomeOK, 0)
	assertEnvelope(t, runApp(t, app, pair.a, "pull", "origin", "main"), "pull", cli.OutcomeOK, 0)
	r1 := pair.remoteTip(t)
	if head(t, pair.a) != r1 || head(t, side) != r0 {
		t.Fatal("fixture did not leave main at R1 and side at R0")
	}

	pulled := runApp(t, app, side, "pull", "origin", "main", "--if-stale", "1h")
	assertEnvelope(t, pulled, "pull", cli.OutcomeOK, 0)
	if state := decodeObject(t, pulled.Result)["state"]; state != "fast-forwarded" || head(t, side) != r1 {
		t.Fatalf("side pull state = %v, head %s", state, head(t, side))
	}
	if state := decodeObject(t, runApp(t, app, side, "pull", "origin", "main", "--if-stale", "1h").Result)["state"]; state != "fresh" {
		t.Fatalf("second side pull state = %v", state)
	}

	appendFile(t, filepath.Join(pair.a, "topics", "why-files.md"), "\nUnstaged.\n")
	dirty := runApp(t, app, pair.a, "pull", "origin", "main", "--if-stale", "1h")
	assertEnvelope(t, dirty, "pull", cli.OutcomeError, 2)
	if dirty.Error == nil || dirty.Error.Kind != cli.ErrorConflict {
		t.Fatalf("dirty if-stale error = %#v", dirty.Error)
	}
}

func TestOperationLockCoversSchemaCopyAndDoctorPathRecover(t *testing.T) {
	pair := newSyncPair(t)
	app := syncApp(t, pair.registry, nil)
	previous := operationLockWait
	operationLockWait = 50 * time.Millisecond
	t.Cleanup(func() { operationLockWait = previous })
	repository, err := gitraw.Discover(context.Background(), pair.a)
	if err != nil {
		t.Fatal(err)
	}
	held, err := advisorylock.TryAcquire(syncstate.OperationLockPath(repository.CommonGitDir), "test holder")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()

	for _, arguments := range [][]string{
		{"--store", pair.a, "schema", "copy", "person@v1", "--format", "json"},
		{"doctor", pair.a, "--recover", "--format", "json"},
	} {
		var stdout, stderr bytes.Buffer
		app.Run(context.Background(), arguments, &stdout, &stderr)
		var envelope wireEnvelope
		if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
			t.Fatalf("%v: decode %q: %v", arguments, stdout.String(), err)
		}
		if envelope.Error == nil || envelope.Error.Reason != "lock-busy" {
			t.Fatalf("%v error = %#v", arguments, envelope.Error)
		}
	}
	// A read-only dry run and a plain doctor never wait for the lock.
	assertEnvelope(t, runApp(t, app, pair.a, "schema", "copy", "person@v1", "--dry-run"), "schema.copy", cli.OutcomeOK, 0)
	var stdout, stderr bytes.Buffer
	// The fixture lacks unrelated integration, so doctor may report issues;
	// it must complete rather than wait.
	if status := app.Run(context.Background(), []string{"doctor", pair.a, "--format", "json"}, &stdout, &stderr); status == 2 {
		t.Fatalf("plain doctor failed: %s", stdout.String())
	}
}
