package managedread

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/gitraw"
)

func TestSameIndexComparesEntriesNotCaches(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			git := func(arguments ...string) {
				t.Helper()
				command := exec.Command("git", append([]string{"-C", root, "-c", "user.name=A", "-c", "user.email=a@example.test", "-c", "commit.gpgsign=false"}, arguments...)...)
				command.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
				if output, err := command.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", arguments, err, output)
				}
			}
			write := func(name, text string) {
				if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			git("init", "-q", "--object-format="+format, "-b", "main")
			write("a.md", "a\n")
			write("b.md", "b\n")
			git("add", ".")
			git("commit", "-qm", "base")
			git("read-tree", "HEAD")
			repository, err := gitraw.Discover(t.Context(), root)
			if err != nil {
				t.Fatal(err)
			}
			index := filepath.Join(repository.GitDir, "index")
			read := func() []byte {
				data, err := os.ReadFile(index)
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			base := read()
			for _, test := range []struct {
				name string
				same bool
				edit func()
			}{
				{"refresh", true, func() {
					when := time.Now().Add(-time.Hour)
					if err := os.Chtimes(filepath.Join(root, "a.md"), when, when); err != nil {
						t.Fatal(err)
					}
					git("status")
				}},
				{"version 4", true, func() { git("update-index", "--index-version", "4") }},
				{"split", true, func() { git("update-index", "--split-index") }},
				{"content", false, func() { write("a.md", "c\n"); git("add", "a.md"); write("a.md", "a\n") }},
				{"mode", false, func() { git("update-index", "--chmod=+x", "a.md") }},
				{"removed", false, func() { git("update-index", "--force-remove", "a.md") }},
				{"assume unchanged", false, func() { git("update-index", "--assume-unchanged", "a.md") }},
				{"skip worktree", false, func() { git("update-index", "--skip-worktree", "a.md") }},
				{"intent to add", false, func() {
					write("c.md", "c\n")
					git("add", "-N", "c.md")
					if err := os.Remove(filepath.Join(root, "c.md")); err != nil {
						t.Fatal(err)
					}
				}},
			} {
				if err := os.WriteFile(index, base, 0o644); err != nil {
					t.Fatal(err)
				}
				test.edit()
				same, err := SameIndex(t.Context(), repository, base, read())
				if err != nil || same != test.same {
					t.Fatalf("%s: same=%t err=%v", test.name, same, err)
				}
			}
			if same, err := SameIndex(t.Context(), repository, base, base[:len(base)/2]); err == nil || same {
				t.Fatal("accepted a truncated index")
			}
		})
	}
}
