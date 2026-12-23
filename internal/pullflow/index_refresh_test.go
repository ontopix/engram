package pullflow

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/gitraw"
)

const refreshTarget = "topics/derived-state.md"

func fastForwardFixture(t *testing.T) pullFixture {
	t.Helper()
	fixture := newPullFixture(t)
	publishRemoteEdit(t, fixture, "Incoming edit.")
	return fixture
}

func publishRemoteEdit(t *testing.T, fixture pullFixture, text string) {
	t.Helper()
	appendTestFile(t, filepath.Join(fixture.remoteWork, filepath.FromSlash(refreshTarget)), "\n"+text+"\n")
	gitTest(t, fixture.remoteWork, "add", refreshTarget)
	gitTest(t, fixture.remoteWork, "commit", "--no-verify", "-m", text)
	gitTest(t, fixture.remoteWork, "push", "origin", "main")
}

// refreshIndex runs the git status of a prompt or an editor, with a stat
// change that makes Git rewrite the index without changing any entry.
func refreshIndex(t *testing.T, root string) {
	t.Helper()
	index := filepath.Join(root, ".git", "index")
	before, entries := readTestFile(t, index), gitTest(t, root, "ls-files", "--stage", "-v")
	when := time.Now().Add(-time.Duration(1+len(before)%50) * time.Hour)
	if err := os.Chtimes(filepath.Join(root, "topics", "why-files.md"), when, when); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "status", "--porcelain=v1")
	if bytes.Equal(before, readTestFile(t, index)) || entries != gitTest(t, root, "ls-files", "--stage", "-v") {
		t.Fatal("fixture did not refresh only the stat data of the index")
	}
}

func assertSettledPull(t *testing.T, fixture pullFixture) {
	t.Helper()
	if got, want := testTip(t, fixture.local), testTip(t, fixture.remoteWork); got != want {
		t.Fatalf("tip = %s, want %s", got, want)
	}
	if status := gitTest(t, fixture.local, "status", "--porcelain=v1"); status != "" {
		t.Fatalf("status = %q", status)
	}
	if err := RequireIdle(openStore(t, fixture.local).Repository()); err != nil {
		t.Fatalf("clone is not idle: %v", err)
	}
}

func interruptPull(t *testing.T, fixture pullFixture, at Phase) *Puller {
	t.Helper()
	puller := New(noopWriter{})
	puller.Fault = func(phase Phase) error {
		if phase == at {
			return errors.New("process died")
		}
		return nil
	}
	if _, err := puller.Pull(t.Context(), openStore(t, fixture.local), "origin", "main"); err == nil {
		t.Fatalf("pull was not interrupted at %s", at)
	}
	puller.Fault = nil
	return puller
}

func TestPullToleratesIndexRefreshAtEveryBoundary(t *testing.T) {
	for _, at := range []Phase{PhaseFastForwarding, PhaseRefUpdated, PhaseHeadUpdated, PhaseIndexUpdated, PhaseWorktreeUpdated} {
		t.Run(string(at), func(t *testing.T) {
			t.Parallel()
			fixture := fastForwardFixture(t)
			puller := New(noopWriter{})
			puller.Fault = func(phase Phase) error {
				if phase == at {
					refreshIndex(t, fixture.local)
				}
				return nil
			}
			result, err := puller.Pull(t.Context(), openStore(t, fixture.local), "origin", "main")
			if err != nil || result.State != FastForwarded {
				t.Fatalf("pull = %#v, %v", result, err)
			}
			assertSettledPull(t, fixture)
		})
	}
}

// The deterministic counterpart of a status that holds Git's own index lock.
func TestPullWaitsForABriefIndexLock(t *testing.T) {
	fixture := fastForwardFixture(t)
	lock := filepath.Join(fixture.local, ".git", "index.lock")
	puller := New(noopWriter{})
	puller.Fault = func(phase Phase) error {
		if phase != PhaseHeadUpdated {
			return nil
		}
		time.AfterFunc(time.Second, func() { _ = os.Remove(lock) })
		return os.WriteFile(lock, nil, 0o600)
	}
	if _, err := puller.Pull(t.Context(), openStore(t, fixture.local), "origin", "main"); err != nil {
		t.Fatal(err)
	}
	assertSettledPull(t, fixture)
}

func TestPullUnderContinuousStatus(t *testing.T) {
	fixture := newPullFixture(t)
	stop := make(chan struct{})
	var group sync.WaitGroup
	for range 2 {
		group.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					_ = exec.Command("git", "-C", fixture.local, "status", "--porcelain=v1").Run()
				}
			}
		})
	}
	stopped := sync.OnceFunc(func() { close(stop); group.Wait() })
	defer stopped()
	for range 5 {
		publishRemoteEdit(t, fixture, "Another incoming edit.")
		if _, err := New(noopWriter{}).Pull(t.Context(), openStore(t, fixture.local), "origin", "main"); err != nil {
			t.Fatal(err)
		}
	}
	stopped()
	assertSettledPull(t, fixture)
}

func TestRecoveryToleratesIndexRefreshInEveryJournalPhase(t *testing.T) {
	for _, test := range []struct {
		journal transitionPhase
		at      Phase
	}{
		{transitionRefDispatched, PhaseRefUpdated},
		{transitionRefsUpdated, PhaseRefUpdated},
		{transitionHeadUpdated, PhaseHeadUpdated},
		{transitionIndexUpdated, PhaseIndexUpdated},
		{transitionWorktreeDone, PhaseWorktreeUpdated},
	} {
		t.Run(string(test.journal), func(t *testing.T) {
			t.Parallel()
			fixture := fastForwardFixture(t)
			puller := interruptPull(t, fixture, test.at)
			repository := openStore(t, fixture.local).Repository()
			setJournalPhase(t, repository, test.journal)
			refreshIndex(t, fixture.local)
			result, err := puller.Recover(t.Context(), fixture.local)
			if err != nil || !result.Performed || result.RecoveryRequired {
				t.Fatalf("recovery = %#v, %v", result, err)
			}
			assertSettledPull(t, fixture)
		})
	}
}

func setJournalPhase(t *testing.T, repository *gitraw.Repository, phase transitionPhase) {
	t.Helper()
	raw := readTestFile(t, transitionPath(repository))
	var record transitionRecord
	if err := decodeCanonical(raw, &record); err != nil {
		t.Fatal(err)
	}
	if _, _, err := setTransitionPhase(repository, record, raw, phase); err != nil {
		t.Fatal(err)
	}
}

func TestRecoveryRejectsRealChangesWithoutLosingThem(t *testing.T) {
	const other = "topics/why-files.md"
	stage := func(t *testing.T, root string) {
		appendTestFile(t, filepath.Join(root, filepath.FromSlash(other)), "\nA later staged edit.\n")
		gitTest(t, root, "add", other)
	}
	flag := func(arguments ...string) func(*testing.T, string) {
		return func(t *testing.T, root string) { gitTest(t, root, append([]string{"update-index"}, arguments...)...) }
	}
	changes := map[string]func(*testing.T, string){
		"content":          stage,
		"assume-unchanged": flag("--assume-unchanged", other),
		"skip-worktree":    flag("--skip-worktree", other),
		"mode":             flag("--chmod=+x", other),
		"removed":          flag("--force-remove", other),
		"intent-to-add": func(t *testing.T, root string) {
			if err := os.WriteFile(filepath.Join(root, "topics", "draft.md"), []byte("Draft.\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			gitTest(t, root, "add", "--intent-to-add", "topics/draft.md")
		},
		"worktree": func(t *testing.T, root string) {
			appendTestFile(t, filepath.Join(root, filepath.FromSlash(refreshTarget)), "\nA later unstaged edit.\n")
		},
	}
	for name, change := range changes {
		for _, at := range []Phase{PhaseHeadUpdated, PhaseWorktreeUpdated} {
			t.Run(name+"/"+string(at), func(t *testing.T) {
				t.Parallel()
				fixture := fastForwardFixture(t)
				puller := interruptPull(t, fixture, at)
				change(t, fixture.local)
				repository := openStore(t, fixture.local).Repository()
				names := []string{filepath.Join(repository.GitDir, "index"), transitionPath(repository),
					filepath.Join(fixture.local, filepath.FromSlash(other)), filepath.Join(fixture.local, filepath.FromSlash(refreshTarget))}
				before := make([][]byte, len(names))
				for i, path := range names {
					before[i] = readTestFile(t, path)
				}
				if _, err := puller.Recover(t.Context(), fixture.local); err == nil || KindOf(err) != ErrorConflict {
					t.Fatalf("recovery accepted a real change: %v", err)
				}
				for i, path := range names {
					// A worktree conflict is found after the index moved to
					// its own recorded final image, as the journal plans.
					if name == "worktree" && at == PhaseHeadUpdated && i == 0 {
						continue
					}
					if !bytes.Equal(before[i], readTestFile(t, path)) {
						t.Fatalf("refused recovery changed %s", filepath.Base(path))
					}
				}
				entries, err := os.ReadDir(repository.GitDir)
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if strings.HasPrefix(entry.Name(), "engram-") || entry.Name() == "index.lock" {
						t.Fatalf("comparison left %s behind", entry.Name())
					}
				}
			})
		}
	}
}

func TestPullRejectsARealIndexChangeDuringReconciliation(t *testing.T) {
	fixture := fastForwardFixture(t)
	puller := New(noopWriter{})
	var staged []byte
	puller.Fault = func(phase Phase) error {
		if phase == PhaseWorktreeUpdated {
			appendTestFile(t, filepath.Join(fixture.local, "topics", "why-files.md"), "\nConcurrent edit.\n")
			gitTest(t, fixture.local, "add", "topics/why-files.md")
			staged = readTestFile(t, filepath.Join(fixture.local, ".git", "index"))
		}
		return nil
	}
	_, err := puller.Pull(t.Context(), openStore(t, fixture.local), "origin", "main")
	if err == nil || !errors.Is(err, ErrRecovery) || !bytes.Equal(staged, readTestFile(t, filepath.Join(fixture.local, ".git", "index"))) {
		t.Fatalf("concurrent staged edit: %v", err)
	}
}
