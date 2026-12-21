//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/keyvault"
	"github.com/ontopix/engram/internal/encrypted/plainblock"
	"github.com/ontopix/engram/internal/encrypted/securestate"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/pullflow"
)

const cloneName, cloneEmail = "Original Writer", "original@example.invalid"

func installOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func installDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	installOK(t, err)
	installOK(t, os.Chmod(dir, 0700))
	return dir
}

func installGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/usr/bin/git", append([]string{"--no-optional-locks", "--no-lazy-fetch",
		"-c", "core.hooksPath=/dev/null", "-c", "maintenance.auto=false", "-c", "gc.auto=0", "-c", "protocol.allow=never"}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_ALLOW_PROTOCOL=", "GIT_ATTR_NOSYSTEM=1", "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid"}
	out, err := cmd.Output()
	installOK(t, err)
	return strings.TrimSpace(string(out))
}

// Use real verification and journal sealing with an in-memory synthetic
// bundle provider. These interruption tests need no external keys or tools
// beyond the system Git.
func installBundle(t *testing.T) *bundle.Verified {
	t.Helper()
	t.Setenv("PATH", "/usr/bin:/bin")
	ctx := t.Context()
	src := installDir(t)
	installGit(t, src, "init", "--quiet", "--template=", "-b", "main")
	installOK(t, os.CopyFS(src, os.DirFS("../../../examples/minimal")))
	installGit(t, src, "add", "--all")
	installGit(t, src, "commit", "--no-gpg-sign", "-qm", "synthetic")
	repo, err := gitraw.Discover(ctx, src)
	installOK(t, err)
	c := bundle.Codec{Scratch: installDir(t), Limits: bundle.SyntheticLimits()}
	exported, err := c.Export(ctx, src, gitraw.OID{}, *repo.Head)
	installOK(t, err)
	b := bundle.Binding{Channel: strings.Repeat("a", 32), Policy: strings.Repeat("b", 64), Writer: strings.Repeat("c", 64)}
	var raw []byte
	sealed, err := c.Seal(ctx, exported, b, func(_ context.Context, r io.Reader, w io.Writer) error {
		data, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		raw = data
		_, err = w.Write(make([]byte, len(data)+1))
		return err
	})
	installOK(t, err)
	opened, err := c.Open(ctx, b, sealed.Parts, func(_ context.Context, r io.Reader, w io.Writer) error {
		if _, err := io.Copy(io.Discard, r); err != nil {
			return err
		}
		_, err := w.Write(raw)
		return err
	})
	installOK(t, err)
	v, err := c.Verify(ctx, opened, nil, nil)
	installOK(t, err)
	return v
}

func interruptedInstall(t *testing.T, v *bundle.Verified, writer bool) *session {
	t.Helper()
	k := sampleKey(t, "alice")
	s := &session{
		req:    Request{Home: installDir(t), To: filepath.Join(installDir(t), "clone")},
		master: bytes.Repeat([]byte{7}, 32),
		keys:   &keyvault.Keys{Public: keyvault.Public{Writer: k.Signing, Recipient: k.Recipient}},
		state:  checkpoint{Remote: "/synthetic", Ref: "refs/heads/main", Anchor: signing(k)},
	}
	if writer {
		s.req.Name, s.req.Email = cloneName, cloneEmail
	}
	var err error
	s.store, err = securestate.Open(t.Context(), s.req.Home)
	installOK(t, err)
	t.Cleanup(func() { _ = s.store.Close() })
	installOK(t, s.placeCheckout(t.Context(), v))
	return s
}

func reopenInstall(t *testing.T, old *session) *session {
	t.Helper()
	installOK(t, old.store.Close())
	store, err := securestate.Open(t.Context(), old.req.Home)
	installOK(t, err)
	t.Cleanup(func() { _ = store.Close() })
	s := &session{req: Request{Home: old.req.Home, Action: "encrypted.recover"}, store: store, keys: old.keys, master: old.master}
	installOK(t, s.load())
	return s
}

func TestInstallationCuts(t *testing.T) {
	v := installBundle(t)
	for _, cut := range []string{"installed", "before writer", "after writer", "before marker", "after marker", "before confirmation", "reader after marker"} {
		t.Run(cut, func(t *testing.T) {
			ctx := t.Context()
			writer := cut != "reader after marker"
			s := interruptedInstall(t, v, writer)
			root := s.state.Root
			id := identity(root)
			if cut != "installed" {
				installOK(t, s.advanceInstall(ctx, v))
			}
			switch cut {
			case "after writer":
				// Interrupt between the physical write and its receipt.
				installOK(t, pullflow.PrepareScopedWriter(ctx, root, cloneName, cloneEmail))
			case "before marker", "after marker", "before confirmation":
				installOK(t, s.advanceInstall(ctx, v))
			}
			marker := s.state.Marker
			switch cut {
			case "after marker", "reader after marker":
				installOK(t, plainblock.Mark(ctx, root, marker))
			case "before confirmation":
				installOK(t, s.advanceInstall(ctx, v))
			}
			config := filepath.Join(root, ".git/config")
			before, err := os.Stat(config)
			installOK(t, err)
			s = reopenInstall(t, s)
			if !writer {
				s.req.Name, s.req.Email = "Injected Writer", "other@example.invalid"
			}
			res, err := s.finishInstall(ctx, v)
			installOK(t, err)
			s = reopenInstall(t, s)
			if res.State != "cloned" || res.Recovery || s.state.Install != nil || !s.bound(ctx) ||
				identity(root) != id || marker != "" && s.state.Marker != marker {
				t.Fatal("lost checkout, marker or confirmation")
			}
			after, err := os.Stat(config)
			installOK(t, err)
			if (cut != "installed" && cut != "before writer") && !os.SameFile(before, after) {
				t.Fatal("replaced existing configuration")
			}
			if writer {
				if installGit(t, root, "config", "--local", "user.name") != cloneName ||
					installGit(t, root, "config", "--local", "user.email") != cloneEmail {
					t.Fatal("lost original writer")
				}
			} else if _, err := os.Lstat(filepath.Join(root, ".git/hooks")); !os.IsNotExist(err) {
				t.Fatal("upgraded reader during recovery")
			}
		})
	}
}

func TestInstallationRejectsDrift(t *testing.T) {
	v := installBundle(t)
	for _, change := range []string{"partial", "wrong writer", "in-place config", "extra hook", "replaced file", "wrong marker", "replaced config", "replaced marker", "missing"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			s := interruptedInstall(t, v, true)
			root := s.state.Root
			admin := filepath.Join(root, ".git")
			installOK(t, s.advanceInstall(ctx, v))
			replace := func(path string) {
				b, err := os.ReadFile(path)
				installOK(t, err)
				info, err := os.Stat(path)
				installOK(t, err)
				installOK(t, os.Rename(path, filepath.Join(filepath.Dir(root), "original")))
				installOK(t, os.WriteFile(path, b, info.Mode()))
			}
			switch change {
			case "partial":
				installOK(t, os.WriteFile(filepath.Join(admin, "config.lock"), []byte("partial"), 0600))
			case "wrong writer":
				installOK(t, pullflow.PrepareScopedWriter(ctx, root, "Another Writer", cloneEmail))
			case "in-place config":
				path := filepath.Join(admin, "config")
				replace(path)
				installOK(t, pullflow.PrepareScopedWriter(ctx, root, cloneName, cloneEmail))
				data, err := os.ReadFile(path)
				installOK(t, err)
				installOK(t, os.Rename(filepath.Join(filepath.Dir(root), "original"), path))
				installOK(t, os.Chmod(path, 0600))
				installOK(t, os.WriteFile(path, data, 0600))
			case "extra hook", "replaced file":
				installOK(t, pullflow.PrepareScopedWriter(ctx, root, cloneName, cloneEmail))
				if change == "extra hook" {
					installOK(t, os.WriteFile(filepath.Join(admin, "hooks/other"), []byte("extra"), 0700))
				} else {
					replace(filepath.Join(root, "README.md"))
				}
			case "wrong marker":
				installOK(t, s.advanceInstall(ctx, v))
				installOK(t, plainblock.Mark(ctx, root, strings.Repeat("1", 64)))
			case "replaced config":
				installOK(t, s.advanceInstall(ctx, v))
				installOK(t, plainblock.Mark(ctx, root, s.state.Marker))
				replace(filepath.Join(admin, "config"))
			case "replaced marker":
				installOK(t, s.advanceInstall(ctx, v))
				installOK(t, s.advanceInstall(ctx, v))
				replace(filepath.Join(admin, "engram-encrypted-v1"))
			case "missing":
				installOK(t, os.Rename(root, root+"-away"))
			}
			s = reopenInstall(t, s)
			old := s.old
			if _, err := s.finishInstall(ctx, v); err != ErrPending {
				t.Fatal("admitted unexplained change", err)
			}
			s = reopenInstall(t, s)
			if s.state.Install == nil || !bytes.Equal(old, s.old) {
				t.Fatal("advanced checkpoint despite drift")
			}
			if change == "missing" {
				if _, err := os.Lstat(root); !os.IsNotExist(err) {
					t.Fatal("reinstalled missing checkout")
				}
			}
		})
	}
}
