//go:build darwin && arm64 && !ios

package bindinggate

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/syncgrant"
)

func TestPhysicalIsolation(t *testing.T) {
	for _, part := range []string{".", ".git", ".git/objects", ".git/refs/heads"} {
		t.Run(part, func(t *testing.T) {
			f := newFixture(t, "sha1")
			r := f.enroll(t, Automatic)
			root := f.g.Pin.Path
			original := filepath.Join(root, part)
			saved := filepath.Join(filepath.Dir(root), "original")
			must(t, os.Rename(original, saved))
			denied(t, f.g.Preflight(t.Context(), r))
			if part == "." {
				moved := f.g
				moved.Pin.Path = saved
				denied(t, moved.Preflight(t.Context(), r))
				var err error
				moved.Pin.Target.Checkout, err = checkout.DestinationID(saved)
				must(t, err)
				denied(t, moved.Preflight(t.Context(), r))
			}
			must(t, os.Mkdir(original, 0700))
			must(t, os.CopyFS(original, os.DirFS(saved)))
			// Byte-identical replacement at the original parent, path,
			// branch and tip is independently well formed.
			if _, err := inspect(t.Context(), f.g.Pin, r.Tip); err != nil {
				t.Fatal(err)
			}
			denied(t, f.g.Preflight(t.Context(), r))
			denied(t, f.g.Bind(t.Context(), r.Tip))
		})
	}
}

func TestLinkedCheckoutAndBranch(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t, "sha256")
	r := f.enroll(t, Guarded)
	gitDir := filepath.Join(f.g.Pin.Path, ".git")
	head := filepath.Join(gitDir, "HEAD")
	for _, raw := range []string{r.Tip + "\n", "ref: refs/heads/other\n", "ref: " + f.g.Pin.Target.Branch + " \n"} {
		must(t, os.WriteFile(head, []byte(raw), 0600))
		denied(t, f.g.Preflight(ctx, r))
	}
	must(t, os.WriteFile(head, []byte("ref: "+f.g.Pin.Target.Branch+"\n"), 0600))
	must(t, f.g.Preflight(ctx, r))

	// Synthetic Git layout only. The sibling uses a gitfile and shares
	// refs through commondir. No existing worktree participates.
	side := filepath.Join(filepath.Dir(f.g.Pin.Path), "side")
	admin := filepath.Join(gitDir, "worktrees", "side")
	must(t, os.Mkdir(side, 0700))
	must(t, os.MkdirAll(admin, 0700))
	must(t, os.WriteFile(filepath.Join(side, ".git"), []byte("gitdir: "+admin+"\n"), 0600))
	must(t, os.WriteFile(filepath.Join(admin, "commondir"), []byte("../..\n"), 0600))
	must(t, os.WriteFile(filepath.Join(admin, "gitdir"), []byte(filepath.Join(side, ".git")+"\n"), 0600))
	must(t, os.WriteFile(filepath.Join(admin, "HEAD"), []byte("ref: "+f.g.Pin.Target.Branch+"\n"), 0600))
	if git(t, side, "rev-parse", "HEAD") != r.Tip {
		t.Fatal("sibling did not share the accepted tip")
	}
	denied(t, f.g.Preflight(ctx, r))
	other := f.g
	other.Pin.Path = side
	var err error
	other.Pin.Target.Checkout, err = checkout.DestinationID(side)
	must(t, err)
	denied(t, other.Preflight(ctx, r))
	if _, err = inspect(ctx, other.Pin, r.Tip); err == nil {
		t.Fatal("gitfile accepted")
	}
}

func TestSameNamedBranchReplacement(t *testing.T) {
	f := newFixture(t, "sha1")
	r := f.enroll(t, Guarded)
	ref := filepath.Join(f.g.Pin.Path, ".git", f.g.Pin.Target.Branch)
	must(t, os.Rename(ref, filepath.Join(filepath.Dir(f.g.Pin.Path), "old-ref")))
	must(t, os.WriteFile(ref, []byte(r.Tip+"\n"), 0600))
	if git(t, f.g.Pin.Path, "rev-parse", "HEAD") != r.Tip {
		t.Fatal("tip changed in fixture")
	}
	denied(t, f.g.Preflight(t.Context(), r))
}

func TestRejectAmbiguousConfigurationBeforeBinding(t *testing.T) {
	f := newFixture(t, "sha1")
	path := filepath.Join(f.g.Pin.Path, ".git", "config")
	pristine, err := os.ReadFile(path)
	must(t, err)
	for name, bad := range map[string]string{
		"remote":              "[remote \"vault\"]\n url = synthetic\n",
		"publication-only":    "[remote \"other\"]\n pushurl = synthetic\n",
		"empty-remote":        "[remote \"unused\"]\n",
		"default":             "[remote]\n pushDefault = hidden\n",
		"push":                "[push]\n default = current\n",
		"upstream":            "[branch \"team/local\"]\n remote = hidden\n",
		"branch-publish":      "[branch \"team/local\"]\n pushRemote = hidden\n",
		"rewrite":             "[url \"hidden\"]\n insteadOf = synthetic\n",
		"publish-rewrite":     "[url \"hidden\"]\n pushInsteadOf = synthetic\n",
		"include":             "[include]\n path = /dev/null\n",
		"conditional":         "[includeIf \"gitdir:**\"]\n path = /dev/null\n",
		"unknown":             "[core]\n extra = yes\n",
		"worktree":            "[core]\n worktree = ../other\n",
		"partial":             "[extensions]\n partialclone = hidden\n",
		"duplicate":           "[CoRE]\n fIlEmOdE = true\n",
		"inconsistent-format": "[extensions]\n objectFormat = sha256\n",
		"driver":              "[core]\n fsmonitor = hidden\n",
		"helper":              "[credential]\n helper = hidden\n",
		"option":              "[core]\n sparseCheckout\n",
		"truncated":           "[core\n",
		"embedded-zero":       "[core]\n ignorecase = false\x00ignored\n",
		"oversized":           "#" + strings.Repeat("x", 8192) + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			must(t, os.WriteFile(path, append(pristine, bad...), 0600))
			if f.g.Bind(t.Context(), f.tip) != ErrBinding {
				t.Fatal("configuration admitted")
			}
		})
	}
	must(t, os.WriteFile(path, pristine, 0600))
	r := f.enroll(t, Manual)
	f.h.during = func(Check) {
		must(t, os.WriteFile(path, append(pristine, []byte("[remote \"hidden\"]\n url = other\n")...), 0600))
	}
	denied(t, f.g.Preflight(t.Context(), r))
}

func TestAdministrationIndirection(t *testing.T) {
	f := newFixture(t, "sha1")
	r := f.enroll(t, Manual)
	dir := filepath.Join(f.g.Pin.Path, ".git")
	for _, name := range []string{"config.worktree", "commondir", "gitdir", "config.lock", "HEAD.lock", "packed-refs",
		"branches", "remotes", "refs/remotes", "objects/info/alternates", "objects/info/http-alternates"} {
		path := filepath.Join(dir, name)
		must(t, os.WriteFile(path, []byte("other"), 0600))
		denied(t, f.g.Preflight(t.Context(), r))
		must(t, os.Remove(path))
	}
	cfg := filepath.Join(dir, "config")
	saved := filepath.Join(filepath.Dir(f.g.Pin.Path), "copy")
	must(t, os.Rename(cfg, saved))
	denied(t, f.g.Preflight(t.Context(), r))
	must(t, os.Symlink(saved, cfg))
	denied(t, f.g.Preflight(t.Context(), r))
	must(t, os.Remove(cfg))
	must(t, os.Link(saved, cfg))
	denied(t, f.g.Preflight(t.Context(), r))
}

func TestSystemGitIsolationAndReaderConfiguration(t *testing.T) {
	f := newFixture(t, "sha256")
	path := filepath.Join(f.g.Pin.Path, ".git", "config")
	raw, err := os.ReadFile(path)
	must(t, err)
	// The local E4 installation and its presentation-only settings.
	raw = []byte(strings.Replace(string(raw), "logallrefupdates = true", "logallrefupdates = false", 1))
	raw = append(raw, []byte("[core]\n hooksPath = /dev/null\n attributesFile = /dev/null\n fsmonitor = false\n autocrlf = false\n sparseCheckout = false\n sparseCheckoutCone = false\n[index]\n sparse = false\n")...)
	must(t, os.WriteFile(path, raw, 0600))
	canary := filepath.Join(privateDir(t), "trace")
	t.Setenv("GIT_TRACE", canary)
	t.Setenv("GIT_DIR", canary)
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "remote.vault.url")
	t.Setenv("GIT_CONFIG_VALUE_0", "outside")
	t.Setenv("PATH", "")
	f.enroll(t, Guarded)
	if _, err := os.Lstat(canary); !os.IsNotExist(err) {
		t.Fatal("ambient trace escaped")
	}
}

func TestPlaintextGrantIsInert(t *testing.T) {
	f := newFixture(t, "sha1")
	ctx := t.Context()
	p := f.g.Pin
	before := snapshot(t, p.Path)
	admin := filepath.Join(p.Path, ".git")
	physical, err := syncgrant.Identify(&gitraw.Repository{Root: p.Path, GitDir: admin, CommonGitDir: admin, HeadRef: p.Target.Branch})
	must(t, err)
	// Model an inherited registry entry without creating a checkout marker.
	physical.Checkout = p.Target.Checkout
	plain := syncgrant.Grant{Binding: physical, Destination: syncgrant.Destination{Remote: p.Alias,
		RemoteRef: p.Target.Ref, URL: f.h.routes[0].Fetch}, MaxAttempts: 1, GrantedAt: "2026-01-01T00:00:00Z"}
	reg, err := syncgrant.New(filepath.Join(privateDir(t), syncgrant.FileName))
	must(t, err)
	_, err = reg.Put(ctx, plain)
	must(t, err)
	found, err := reg.Lookup(physical)
	must(t, err)
	if found == nil || *found != plain {
		t.Fatal("missing plaintext fixture")
	}
	auto := f.request(Automatic, Synchronize)
	auto.ID = plain.Destination.ID()
	denied(t, f.g.Preflight(ctx, auto))
	must(t, f.g.Bind(ctx, f.tip))
	denied(t, f.g.Preflight(ctx, auto))
	raw, err := os.ReadFile(reg.Path())
	must(t, err)
	f.v.raw = raw
	f.v.seal.Digest = sha256.Sum256(raw)
	denied(t, f.g.Preflight(ctx, auto))
	if snapshot(t, p.Path) != before {
		t.Fatal("marker or checkout changes detected")
	}
}
