//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package plainblock

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const testID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func runGit(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", root, "-c", "maintenance.auto=false", "-c", "gc.auto=0", "-c", "user.name=Test", "-c", "user.email=t@example.invalid"}, args...)...)
	cmd.Env = []string{"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL="}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func fixture(t *testing.T, extra ...string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, root, append([]string{"init", "--template=", "-b", "main"}, extra...)...)
	runGit(t, root, "commit", "--allow-empty", "-m", "synthetic")
	return root
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestMarkerExactExclusiveAndPrivate(t *testing.T) {
	ctx := t.Context()
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			root := fixture(t, "--object-format="+format)
			git := filepath.Join(root, ".git")
			config := filepath.Join(git, "config")
			before, err := os.ReadFile(config)
			must(t, err)
			must(t, ValidSource(ctx, root))
			if marked, err := IsMarked(ctx, root); marked || err != nil || Check(ctx, root, testID) == nil {
				t.Fatal("wrong unmarked state")
			}
			for _, id := range []string{"", testID[:63], testID + "\n", strings.ToUpper(testID), strings.Repeat("x", 64)} {
				if Mark(ctx, root, id) == nil {
					t.Fatal("accepted invalid id")
				}
			}
			must(t, Mark(ctx, root, testID))
			must(t, Check(ctx, root, testID))
			other := strings.Repeat("b", 64)
			if Mark(ctx, root, testID) == nil || Mark(ctx, root, other) == nil || Check(ctx, root, other) == nil {
				t.Fatal("replaced or accepted another binding")
			}
			after, err := os.ReadFile(config)
			must(t, err)
			if !bytes.Equal(before, after) {
				t.Fatal("marker modified configuration")
			}
			path := filepath.Join(git, marker)
			for _, change := range []func() error{
				func() error { return os.Chmod(path, 0644) },
				func() error { must(t, os.Chmod(path, 0600)); return os.WriteFile(path, []byte(testID), 0600) },
				func() error { return os.WriteFile(path, []byte(testID+"\n\n"), 0600) },
				func() error { return os.WriteFile(path, nil, 0600) },
				func() error { must(t, os.Remove(path)); return os.Symlink("missing", path) },
				func() error { must(t, os.Remove(path)); return os.Mkdir(path, 0700) },
			} {
				must(t, change())
				if marked, err := IsMarked(ctx, root); !marked || err != nil {
					t.Fatal("damaged marker allowed plaintext")
				}
				if Check(ctx, root, testID) == nil || Mark(ctx, root, other) == nil {
					t.Fatal("damaged marker accepted or replaced")
				}
			}
		})
	}
}

func TestMarkerLateralPaths(t *testing.T) {
	ctx := t.Context()
	root := fixture(t)
	link := filepath.Join(t.TempDir(), "alias")
	must(t, os.Symlink(root, link))
	if ValidSource(ctx, link) == nil || Mark(ctx, link, testID) == nil {
		t.Fatal("registered through symlink")
	}
	must(t, Mark(ctx, root, testID))
	side := filepath.Join(t.TempDir(), "side")
	runGit(t, root, "worktree", "add", "-b", "side", side)
	sub := filepath.Join(side, "nested")
	must(t, os.Mkdir(sub, 0700))
	for _, dir := range []string{root, link, side, sub, filepath.Join(side, ".git"), filepath.Join(root, ".git"), filepath.Join(root, ".git", "worktrees", "side")} {
		if marked, err := IsMarked(ctx, dir); !marked || err != nil {
			t.Fatalf("missed common marker via %s: %v", dir, err)
		}
		if ValidSource(ctx, dir) == nil || Mark(ctx, dir, testID) == nil || Check(ctx, dir, testID) == nil {
			t.Fatal("shared repository treated as dedicated")
		}
	}
}

func TestSourceRejectsAmbiguousTopology(t *testing.T) {
	ctx := t.Context()
	separate := fixture(t, "--separate-git-dir="+filepath.Join(t.TempDir(), "admin"))
	if Mark(ctx, separate, testID) == nil {
		t.Fatal("registered a separate gitdir")
	}
	root := fixture(t)
	for _, name := range []string{"commondir", "worktrees", "gitdir", "config.worktree", "config.lock",
		"branches/origin", "remotes/origin", "shallow", "info/grafts", "objects/info/alternates",
		"objects/info/http-alternates", "objects/pack/x.promisor", "hooks/pre-push", "refs/remotes/origin/main"} {
		path := filepath.Join(root, ".git", name)
		must(t, os.MkdirAll(filepath.Dir(path), 0700))
		must(t, os.WriteFile(path, nil, 0600))
		if ValidSource(ctx, root) == nil || Mark(ctx, root, testID) == nil {
			t.Fatalf("admitted %s", name)
		}
		must(t, os.Remove(path))
		if name == "remotes/origin" || name == "refs/remotes/origin/main" {
			must(t, os.Remove(filepath.Dir(path)))
		}
	}
	must(t, ValidSource(ctx, root))
	for _, name := range []string{"config", "HEAD", "objects", "refs", "."} {
		path := filepath.Join(root, ".git", name)
		must(t, os.Rename(path, path+".real"))
		must(t, os.Symlink(path+".real", path))
		if Mark(ctx, root, testID) == nil {
			t.Fatalf("admitted symlink %s", name)
		}
		must(t, os.Remove(path))
		must(t, os.Rename(path+".real", path))
	}
}

func TestSourceRejectsUnsafeConfig(t *testing.T) {
	ctx := t.Context()
	root := fixture(t)
	path := filepath.Join(root, ".git", "config")
	base, err := os.ReadFile(path)
	must(t, err)
	for _, extra := range []string{
		"[remote \"origin\"]\n", "[remote \"origin\"]\n url = file:///private\n",
		"[branch \"main\"]\n remote = origin\n", "[remote]\n pushDefault = x\n",
		"[include]\n path = secret\n", "[includeIf \"gitdir:**\"]\n path = secret\n",
		"[url \"bad\"]\n insteadOf = x\n", "[credential]\n helper = !false\n",
		"[core]\n worktree = ..\n", "[core]\n sshCommand = false\n", "[core]\n hooksPath = /tmp\n",
		"[core]\n fsmonitor = false-command\n", "[core]\n bare = false\n",
		"[filter \"unsafe\"]\n clean = false\n", "[uploadpack]\n packObjectsHook = false\n",
		"[extensions]\n partialclone = origin\n", "[alias]\n sync = !false\n", "[unknown]\n key\n",
	} {
		must(t, os.WriteFile(path, append(base, extra...), 0600))
		if ValidSource(ctx, root) == nil || Mark(ctx, root, testID) == nil {
			t.Fatalf("admitted %q", extra)
		}
	}
	must(t, os.WriteFile(path, base, 0600))
	must(t, Mark(ctx, root, testID))
	must(t, os.WriteFile(path, append(base, "[remote \"origin\"]\n url = file:///private\n"...), 0600))
	if Check(ctx, root, testID) == nil {
		t.Fatal("remote added after registration")
	}
}

func TestMarkerCancellationAndConcurrentCreation(t *testing.T) {
	root := fixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if Mark(ctx, root, testID) == nil || Check(ctx, root, testID) == nil || ValidSource(ctx, root) == nil {
		t.Fatal("cancellation ignored")
	}
	if _, err := IsMarked(ctx, root); err == nil {
		t.Fatal("unmarked on cancellation")
	}
	results := make(chan string, 2)
	var wg sync.WaitGroup
	for _, id := range []string{testID, strings.Repeat("a", 64)} {
		wg.Go(func() {
			if Mark(t.Context(), root, id) == nil {
				results <- id
			}
		})
	}
	wg.Wait()
	if len(results) != 1 {
		t.Fatalf("successful writers = %d", len(results))
	}
	must(t, Check(t.Context(), root, <-results))
}
