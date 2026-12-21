//go:build (darwin && arm64) || (linux && (amd64 || arm64))

package checkout

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/checkout/host"
	"github.com/ontopix/engram/internal/gitpresent"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
)

const branch = "refs/heads/host/approved"

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func privateDir(t *testing.T) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(t.TempDir())
	check(t, err)
	check(t, os.Chmod(path, 0700))
	return path
}

func missing(t *testing.T, name string) {
	t.Helper()
	if _, err := os.Lstat(name); !os.IsNotExist(err) {
		t.Fatalf("unexpected path %s: %v", name, err)
	}
}

func git(t *testing.T, dir string, args ...string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), host.Git, append([]string{"--no-lazy-fetch", "--no-replace-objects", "-c", "core.hooksPath=" + os.DevNull, "-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_ALLOW_PROTOCOL=", "GIT_ATTR_NOSYSTEM=1", "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid", "GIT_AUTHOR_DATE=2026-01-01T00:00:00Z",
		"GIT_COMMITTER_DATE=2026-01-01T00:00:00Z"}
	out, err := cmd.Output()
	check(t, err)
	return out
}

type fixture struct {
	root, marker       string
	exported, received *bundle.Verified
}

func example(t *testing.T, format gitraw.ObjectFormat, incremental bool) fixture {
	t.Helper()
	t.Setenv("PATH", filepath.Dir(host.Git)+":/usr/bin:/bin")
	ctx := t.Context()
	f := fixture{root: privateDir(t), marker: filepath.Join(privateDir(t), "hook-ran")}
	git(t, f.root, "init", "--quiet", "--template=", "--object-format="+string(format), "--initial-branch=source")
	check(t, os.CopyFS(f.root, os.DirFS("../../../examples/minimal")))
	hook := filepath.Join(f.root, ".engram/hooks/prepare-changeset/10-local.sh")
	check(t, os.MkdirAll(filepath.Dir(hook), 0700))
	check(t, os.WriteFile(hook, []byte("#!/usr/bin/env sh\necho ran > '"+f.marker+"'\nexit 1\n"), 0755))
	check(t, os.WriteFile(filepath.Join(f.root, "old.bin"), []byte{1, 0, 2, 255}, 0644))
	check(t, os.WriteFile(filepath.Join(f.root, "bytes.bin"), bytes.Repeat([]byte{0, 255, '\r', '\n'}, 4096), 0644))
	c := bundle.Codec{Scratch: privateDir(t), Limits: bundle.SyntheticLimits()}
	binding := bundle.Binding{Channel: strings.Repeat("a", 32), Policy: strings.Repeat("b", 64), Writer: strings.Repeat("c", 64)}
	var base gitraw.OID
	commit := func() {
		git(t, f.root, "add", "--all")
		git(t, f.root, "commit", "--no-gpg-sign", "-m", "synthetic")
		tip, err := gitraw.ParseOID(format, strings.TrimSpace(string(git(t, f.root, "rev-parse", "HEAD"))))
		check(t, err)
		f.exported, err = c.Export(ctx, f.root, base, tip)
		check(t, err)
		// Isolate the checkout contract. No keys or cryptography. Carry
		// synthetic plaintext in memory only, as in the bundle tests.
		var plain []byte
		sealed, err := c.Seal(ctx, f.exported, binding, func(_ context.Context, in io.Reader, out io.Writer) error {
			var err error
			plain, err = io.ReadAll(in)
			if err != nil {
				return err
			}
			_, err = out.Write(bytes.Repeat([]byte{42}, len(plain)+1))
			return err
		})
		check(t, err)
		opened, err := c.Open(ctx, binding, sealed.Parts, func(_ context.Context, in io.Reader, out io.Writer) error {
			if _, err := io.Copy(io.Discard, in); err != nil {
				return err
			}
			_, err := out.Write(plain)
			return err
		})
		check(t, err)
		f.received, err = c.Verify(ctx, opened, f.received, nil)
		check(t, err)
		base = tip
	}
	commit()
	if incremental {
		check(t, os.Remove(filepath.Join(f.root, "old.bin")))
		check(t, os.WriteFile(filepath.Join(f.root, "new.bin"), []byte{0, 1, 2, 3, 255}, 0600))
		commit()
	}
	return f
}

func prepare(t *testing.T, v *bundle.Verified, destination string) *Prepared {
	t.Helper()
	p, err := Stage(t.Context(), v, v.Range(), destination, branch)
	check(t, err)
	t.Cleanup(func() { _ = p.Abort(context.Background()) })
	return p
}

func audit(t *testing.T, root string) *managedread.AcceptedAudit {
	t.Helper()
	store, err := managedread.Open(t.Context(), root)
	check(t, err)
	a, err := store.AuditAccepted(t.Context())
	check(t, err)
	if a.Validation.Status != checker.StatusComplete || a.Validation.HasErrors() {
		t.Fatal("incomplete audit")
	}
	status, err := store.Status(t.Context())
	check(t, err)
	if len(status.Staged)+len(status.Unstaged) != 0 || status.Upstream != nil {
		t.Fatal("dirty or tracking")
	}
	return a
}

func TestRoundTrip(t *testing.T) {
	for _, format := range []gitraw.ObjectFormat{gitraw.SHA1, gitraw.SHA256} {
		t.Run(string(format), func(t *testing.T) {
			f := example(t, format, true)
			before := audit(t, f.root)
			tip := f.received.Range().Tip
			ids := strings.Fields(string(git(t, f.root, "rev-list", "--objects", "--no-object-names", tip.String())))
			index := git(t, f.root, "ls-files", "--stage", "-z")
			tree := make(map[string][]byte)
			for _, name := range strings.Split(strings.TrimSuffix(string(git(t, f.root, "ls-files", "-z")), "\x00"), "\x00") {
				data, err := os.ReadFile(filepath.Join(f.root, name))
				check(t, err)
				tree[name] = data
			}
			// Destroy only this test's disposable source before acquisition.
			check(t, os.RemoveAll(f.root))
			dest := filepath.Join(privateDir(t), "local store")
			id, err := DestinationID(dest)
			check(t, err)
			p := prepare(t, f.received, dest)
			missing(t, dest)
			if out := fmt.Sprintf("%+v %#v %v", p, p, p.Receipt()); strings.Contains(out, p.Receipt().Name) || strings.Contains(out, dest) {
				t.Fatal("private evidence in diagnostics")
			}
			check(t, p.Install(t.Context()))
			check(t, p.Abort(t.Context()))
			if after, err := DestinationID(dest); err != nil || after != id || len(id) != 64 {
				t.Fatal("destination identity changed across installation", err)
			}
			check(t, VerifyInstalled(t.Context(), dest, branch, f.received.Range(), p.Receipt()))
			missing(t, filepath.Join(filepath.Dir(dest), p.Receipt().Name))
			missing(t, f.marker)
			if string(git(t, dest, "symbolic-ref", "HEAD")) != branch+"\n" ||
				string(git(t, dest, "for-each-ref", "--format=%(refname) %(objectname)")) != branch+" "+tip.String()+"\n" ||
				len(git(t, dest, "remote")) != 0 {
				t.Fatal("unexpected ref or remote")
			}
			for _, name := range []string{"hooks", "objects/info/alternates", "objects/info/http-alternates", "info/grafts", "shallow", "logs", "config.worktree"} {
				missing(t, filepath.Join(dest, ".git", name))
			}
			cfg := string(git(t, dest, "config", "--local", "--list"))
			if strings.Contains(cfg, "remote.") || strings.Contains(cfg, "branch.") || strings.Contains(cfg, dest) || strings.Contains(cfg, f.root) {
				t.Fatal("authority in config")
			}
			ok, err := gitpresent.HasCacheExclusion(filepath.Join(dest, ".git"))
			if !ok || err != nil {
				t.Fatal("missing cache exclusion")
			}
			if !bytes.Equal(index, git(t, dest, "ls-files", "--stage", "-z")) ||
				len(git(t, dest, "status", "--porcelain=v1", "--ignored", "--untracked-files=all")) != 0 {
				t.Fatal("dirty or changed index")
			}
			after := audit(t, dest)
			if !reflect.DeepEqual(before.Audits, after.Audits) || !reflect.DeepEqual(before.Validation, after.Validation) {
				t.Fatal("history audit changed")
			}
			actual := strings.Fields(string(git(t, dest, "cat-file", "--batch-all-objects", "--batch-check=%(objectname)")))
			slices.Sort(actual)
			slices.Sort(ids)
			if !slices.Equal(ids, actual) {
				t.Fatal("object inventory mismatch")
			}
			for _, name := range actual {
				id, err := gitraw.ParseOID(format, name)
				check(t, err)
				obj, err := f.received.ReadObject(t.Context(), id)
				check(t, err)
				if !bytes.Equal(obj.Data, git(t, dest, "cat-file", string(obj.Type), name)) {
					t.Fatal("object changed")
				}
			}
			for name, want := range tree {
				got, err := os.ReadFile(filepath.Join(dest, name))
				check(t, err)
				info, err := os.Lstat(filepath.Join(dest, name))
				check(t, err)
				if !bytes.Equal(want, got) || (info.Mode()&0111 != 0) != strings.HasSuffix(name, ".sh") {
					t.Fatal("bytes or modes changed")
				}
			}
			missing(t, filepath.Join(dest, "old.bin"))
			check(t, os.WriteFile(filepath.Join(dest, "work"), []byte("mine"), 0600))
			if err := VerifyInstalled(t.Context(), dest, branch, f.received.Range(), p.Receipt()); err != ErrChanged {
				t.Fatal("changed installation accepted", err)
			}
			if p.Install(t.Context()) != ErrChanged || Discard(t.Context(), dest, p.Receipt()) != ErrChanged {
				t.Fatal("reused publication")
			}
			if _, err := os.Stat(filepath.Join(dest, "work")); err != nil {
				t.Fatal("deleted installed work")
			}
		})
	}
}
