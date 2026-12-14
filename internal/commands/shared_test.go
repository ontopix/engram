package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/clonesync"
)

func sharedEvidence(t *testing.T, app *cli.App, root string, args ...string) map[string]any {
	t.Helper()
	report := runApp(t, app, root, append([]string{"shared"}, args...)...)
	assertEnvelope(t, report, "shared", cli.OutcomeOK, 0)
	return decodeObject(t, report.Result)
}

func TestSharedSeparatesObservedIntegratedPublishedAndDraft(t *testing.T) {
	pair := newSyncPair(t)
	app := syncApp(t, pair.registry, nil)
	start := pair.remoteTip(t)
	export := filepath.Join(t.TempDir(), "evidence")
	assertEnvelope(t, runApp(t, app, pair.a, "shared", "--export", export), "shared", cli.OutcomeIndeterminate, 3)
	if _, err := os.Stat(export); !os.IsNotExist(err) {
		t.Fatal("snapshot created without evidence")
	}
	assertEnvelope(t, runApp(t, app, pair.a, "sync"), "sync", cli.OutcomeOK, 0)
	assertEnvelope(t, commitChange(t, app, pair.b, "topics/why-files.md", "Already on the branch.", "--sync"), "commit", cli.OutcomeOK, 0)
	remote := pair.remoteTip(t)
	assertEnvelope(t, commitChange(t, app, pair.a, "topics/derived-state.md", "Unpublished.", "--no-sync"), "commit", cli.OutcomeOK, 0)
	local := head(t, pair.a)
	appendFile(t, filepath.Join(pair.a, "README.md"), "\nPrivate draft.\n")
	if got := sharedEvidence(t, app, pair.a); got["read_commit"] != start || got["refreshed"] != false || got["publication"] != "unconfirmed" {
		t.Fatalf("cached view = %#v", got)
	}
	got := sharedEvidence(t, app, pair.a, "--refresh", "--export", export)
	if got["remote_ref"] != "refs/heads/main" || got["observed_tip"] != remote || got["read_commit"] != remote || got["refreshed"] != true ||
		got["observed_at"] == nil || got["integrated_tip"] != start || got["integrated_at"] == nil || got["local_tip"] != local ||
		got["publication"] != "unconfirmed" || got["recovery"] != false || got["base"] != got["destination_id"].(string)+":"+remote {
		t.Fatalf("shared evidence = %#v", got)
	}
	for _, name := range []string{"README.md", "topics/derived-state.md", "topics/why-files.md", ".engram/root.yaml"} {
		data, err := os.ReadFile(filepath.Join(export, name))
		if err != nil || string(data) != managedGit(t, pair.remote, "cat-file", "blob", remote+":"+name) {
			t.Fatalf("different shared bytes in %s: %v, %q", name, err, data)
		}
	}
	if head(t, pair.a) != local || !strings.Contains(managedGit(t, pair.a, "diff"), "Private draft.") || pair.remoteTip(t) != remote {
		t.Fatal("shared read changed the draft or accepted history")
	}
	assertEnvelope(t, runApp(t, app, pair.a, "shared", "--export", export), "shared", cli.OutcomeError, 2)
	assertEnvelope(t, runApp(t, app, pair.a, "shared", "--export", filepath.Join(pair.a, "nested")), "shared", cli.OutcomeError, 2)
	if err := os.Rename(pair.remote, pair.remote+".offline"); err != nil {
		t.Fatal(err)
	}
	if offline := sharedEvidence(t, app, pair.a); offline["read_commit"] != remote || offline["observed_at"] != got["observed_at"] {
		t.Fatalf("offline evidence = %#v", offline)
	}
	assertEnvelope(t, runApp(t, app, pair.a, "shared", "--refresh"), "shared", cli.OutcomeError, 2)
}

func TestSharedGrantIsNotUpstreamAndRequiresExactDestination(t *testing.T) {
	p := newSyncPair(t)
	app := syncApp(t, p.registry, nil)
	managedGit(t, p.a, "push", "--no-verify", "origin", "main:shared")
	assertEnvelope(t, runApp(t, app, p.a, "config", "sync", "grant", "origin", "shared"), "config.sync.grant", cli.OutcomeOK, 0)
	assertEnvelope(t, commitChange(t, app, p.a, "topics/why-files.md", "Only shared."), "commit", cli.OutcomeOK, 0)
	got := sharedEvidence(t, app, p.a)
	if got["read_commit"] != head(t, p.a) || got["read_commit"] == p.remoteTip(t) || got["remote_ref"] != "refs/heads/shared" || got["publication"] != "confirmed" {
		t.Fatalf("granted evidence = %#v", got)
	}
	assertEnvelope(t, runApp(t, app, p.a, "sync", "--expect-remote", got["base"].(string)), "sync", cli.OutcomeError, 2)
	managedGit(t, p.a, "remote", "set-url", "origin", "https://example.test/other.git")
	refused := runApp(t, app, p.a, "shared")
	if refused.Error == nil || refused.Error.Reason != "destination-changed" {
		t.Fatalf("destination drift = %#v", refused)
	}
}

func TestSharedRefreshNeverMakesObservedChangeFresh(t *testing.T) {
	p := newSyncPair(t)
	app := syncApp(t, p.registry, nil)
	assertEnvelope(t, runApp(t, app, p.b, "sync"), "sync", cli.OutcomeOK, 0)
	assertEnvelope(t, commitChange(t, app, p.a, "topics/why-files.md", "Changed.", "--sync"), "commit", cli.OutcomeOK, 0)
	observed := sharedEvidence(t, app, p.b, "--refresh")
	if observed["read_commit"] != p.remoteTip(t) || observed["read_commit"] == observed["integrated_tip"] || observed["publication"] != "confirmed" {
		t.Fatalf("observation = %#v", observed)
	}
	assertEnvelope(t, runApp(t, app, p.b, "pull", "--if-stale", "1h"), "pull", cli.OutcomeOK, 0)
	if head(t, p.b) != p.remoteTip(t) {
		t.Fatal("skipped an unintegrated observation")
	}
}

func TestSyncGuardedDecision(t *testing.T) {
	for _, scenario := range []string{"unchanged", "revoked", "late-revocation", "deleted", "different-branch"} {
		t.Run(scenario, func(t *testing.T) {
			p := newSyncPair(t)
			other := syncApp(t, p.registry, nil)
			count := 0
			revoke := func() {
				assertEnvelope(t, commitChange(t, other, p.b, "topics/derived-state.md", "Approval revoked.", "--sync"), "commit", cli.OutcomeOK, 0)
			}
			app := syncApp(t, p.registry, func(s *clonesync.Syncer) {
				s.BeforePublish = func(int) {
					count++
					if scenario == "late-revocation" {
						revoke()
					}
				}
			})
			base := sharedEvidence(t, app, p.a, "--refresh")["base"].(string)
			assertEnvelope(t, commitChange(t, app, p.a, "topics/why-files.md", "Based on approval.", "--no-sync"), "commit", cli.OutcomeOK, 0)
			decision := head(t, p.a)
			args := []string{"sync", "--expect-remote", base}
			switch scenario {
			case "revoked":
				revoke()
			case "deleted":
				managedGit(t, p.remote, "update-ref", "-d", "refs/heads/main")
			case "different-branch":
				managedGit(t, p.b, "push", "--no-verify", "origin", "main:other")
				args = append(args, "origin", "other")
			}
			before := remoteRefs(t, p.remote)
			got := runApp(t, app, p.a, args...)
			if scenario == "unchanged" {
				assertEnvelope(t, got, "sync", cli.OutcomeOK, 0)
				if p.remoteTip(t) != decision || count != 1 {
					t.Fatal("decision was not published exactly once")
				}
				return
			}
			assertEnvelope(t, got, "sync", cli.OutcomeError, 2)
			want := "base-changed"
			if scenario == "different-branch" {
				want = "destination-changed"
			}
			if got.Error == nil || got.Error.Reason != want || count > 1 || head(t, p.a) != decision {
				t.Fatalf("guard failure = %#v, attempts = %d", got, count)
			}
			if scenario == "late-revocation" {
				if count != 1 || p.remoteTip(t) != head(t, p.b) {
					t.Fatal("late revocation was overwritten")
				}
			} else if before != remoteRefs(t, p.remote) {
				t.Fatal("guard failure changed remote refs")
			}
		})
	}
}

func TestSyncCannotCreateAnAbsentBranchEvenAfterRestart(t *testing.T) {
	p := newSyncPair(t)
	app := syncApp(t, p.registry, nil)
	assertEnvelope(t, runApp(t, app, p.a, "config", "sync", "grant"), "config.sync.grant", cli.OutcomeOK, 0)
	managedGit(t, p.remote, "update-ref", "-d", "refs/heads/main")
	report := commitChange(t, app, p.a, "topics/why-files.md", "Pending.")
	assertEnvelope(t, report, "commit", cli.OutcomeIssues, 1)
	accepted := decodeObject(t, report.Result)
	nested := accepted["sync"].(map[string]any)
	if accepted["commit"] != head(t, p.a) || nested["outcome"] != "issues" || nested["result"].(map[string]any)["stop"].(map[string]any)["cause"] != "remote-deleted" {
		t.Fatalf("nested commit = %#v", accepted)
	}
	second := syncApp(t, p.registry, nil)
	assertEnvelope(t, runApp(t, second, p.a, "sync", "origin", "main"), "sync", cli.OutcomeIssues, 1)
	if strings.TrimSpace(remoteRefs(t, p.remote)) != "" {
		t.Fatal("sync recreated deleted branch")
	}
	assertEnvelope(t, runApp(t, second, p.a, "push", "origin", "main"), "push", cli.OutcomeOK, 0)
	if p.remoteTip(t) != head(t, p.a) {
		t.Fatal("explicit creation failed")
	}
}

func TestSharedRejectsInvalidHistoryAndKeepsLastIntegration(t *testing.T) {
	p := newSyncPair(t)
	app := syncApp(t, p.registry, nil)
	assertEnvelope(t, runApp(t, app, p.a, "sync"), "sync", cli.OutcomeOK, 0)
	old := p.remoteTip(t)
	// The tip tree is valid, but a two-parent update bypasses managed acceptance.
	assertEnvelope(t, commitChange(t, app, p.b, "topics/why-files.md", "Intermediate.", "--sync"), "commit", cli.OutcomeOK, 0)
	parent := p.remoteTip(t)
	tree := strings.TrimSpace(managedGit(t, p.remote, "rev-parse", "HEAD^{tree}"))
	merge := strings.TrimSpace(managedGit(t, p.remote, "-c", "user.name=Other", "-c", "user.email=other@example.test", "commit-tree", tree, "-p", parent, "-p", old, "-m", "External merge"))
	managedGit(t, p.remote, "update-ref", "refs/heads/main", merge, parent)
	target := filepath.Join(t.TempDir(), "export")
	got := runApp(t, app, p.a, "shared", "--refresh", "--export", target)
	assertEnvelope(t, got, "shared", cli.OutcomeIssues, 1)
	view := decodeObject(t, got.Result)
	if view["read_commit"] != nil || view["base"] != nil || view["observed_tip"] != merge ||
		view["integrated_tip"] != old || head(t, p.a) != old || len(view["validation"].(map[string]any)["findings"].([]any)) == 0 {
		t.Fatalf("invalid lineage evidence = %#v", view)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("exported invalid history")
	}
}
