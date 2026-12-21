//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package localrepo

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRestoredPacks(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	ctx := WithPackChecks(t.Context())
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			root, err := filepath.EvalSymlinks(t.TempDir())
			must(err)
			must(os.Chmod(root, 0700))
			git := func(args ...string) {
				t.Helper()
				cmd := exec.CommandContext(ctx, Git, append([]string{"-c", "core.hooksPath=/dev/null", "-c", "protocol.allow=never", "-c", "maintenance.auto=false", "-c", "gc.auto=0", "-c", "user.name=Writer", "-c", "user.email=writer@example.invalid"}, args...)...)
				cmd.Dir = root
				cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ALLOW_PROTOCOL=", "GIT_TERMINAL_PROMPT=0"}
				must(cmd.Run())
			}
			git("init", "-q", "--template=", "--object-format="+format, "-b", "main")
			must(os.WriteFile(filepath.Join(root, "note"), []byte("synthetic\n"), 0600))
			git("add", "note")
			git("commit", "-qm", "fixture")
			dir := filepath.Join(root, ".git", "objects", "pack")
			raw := Inspect(ctx, root)
			if raw == nil {
				t.Fatal("loose fixture refused")
			}
			git("-c", "pack.writeReverseIndex=true", "repack", "-adq")
			files, err := filepath.Glob(filepath.Join(dir, "*.pack"))
			must(err)
			if len(files) != 1 {
				t.Fatal("expected one pack")
			}
			stem := strings.TrimSuffix(files[0], ".pack")
			check := func(want bool) {
				t.Helper()
				got := InspectScoped(ctx, root)
				if (got != nil) != want || want && !bytes.Equal(raw, got) {
					t.Fatal("unexpected scoped pack decision", want)
				}
				if Inspect(ctx, root) != nil {
					t.Fatal("relaxed provisioning or laboratory profile")
				}
			}
			check(true)
			check(true)
			for _, ext := range []string{".idx", ".pack", ".rev"} {
				name := stem + ext
				saved := filepath.Join(root, "original")
				data, err := os.ReadFile(name)
				must(err)
				must(os.Rename(name, saved))
				check(ext == ".rev")
				if _, err := os.Lstat(name); !os.IsNotExist(err) {
					t.Fatal("verification generated a file")
				}
				must(os.Symlink(saved, name))
				check(false)
				must(os.Remove(name))
				must(os.Link(saved, name))
				check(false)
				must(os.Remove(name))
				data[len(data)/2] ^= 1
				must(os.WriteFile(name, data, 0600))
				check(false)
				must(os.Remove(name))
				must(os.Rename(saved, name))
				check(true)
			}
			for _, name := range []string{stem + ".promisor", stem + ".keep", filepath.Join(dir, "multi-pack-index"), filepath.Join(dir, "pack-x.pack")} {
				must(os.WriteFile(name, []byte("synthetic"), 0600))
				check(false)
				must(os.Remove(name))
			}
			for _, ext := range []string{".pack", ".idx", ".rev"} {
				newName := filepath.Join(dir, "pack-"+strings.Repeat("0", len(filepath.Base(stem))-5)+ext)
				must(os.Rename(stem+ext, newName))
			}
			check(false)
		})
	}
}
