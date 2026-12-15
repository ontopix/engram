//go:build (darwin && arm64) || (linux && (amd64 || arm64))

package localbare

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/gitraw"
)

func nestedDir(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	dir := filepath.Join(root, ".private", "transport with spaces")
	must(t, os.MkdirAll(dir, 0700))
	return dir
}

func persistentFixture(t *testing.T, format gitraw.ObjectFormat) store {
	t.Helper()
	t.Setenv("PATH", "/usr/bin:/bin")
	dir, b := nestedDir(t), binding(format)
	pin, err := CreatePersistent(t.Context(), dir, b)
	must(t, err)
	return store{dir: dir, binding: b, pin: pin, mode: persistent}
}

func TestPersistentReopen(t *testing.T) {
	for _, format := range []gitraw.ObjectFormat{gitraw.SHA1, gitraw.SHA256} {
		t.Run(string(format), func(t *testing.T) {
			ctx := t.Context()
			s := persistentFixture(t, format)
			b := s.binding
			c := s.client(t)
			a := start(t, c)
			g := pair(t, s.client(t), a)
			if got, err := s.client(t).Observe(ctx, a.Tip); err != nil || got != g.Tip {
				t.Fatal("lost published pair", err)
			}
			if _, err := CreatePersistent(ctx, s.dir, b); !errors.Is(err, outergit.ErrChanged) {
				t.Fatal("reinitialized", err)
			}
			if _, err := Open(ctx, s.dir, b, s.pin); err == nil {
				t.Fatal("lab admitted nested path")
			}
			for _, pin := range []Identity{{}, {1}} {
				if _, err := OpenPersistent(ctx, s.dir, b, pin); err == nil {
					t.Fatal("reopened without exact pin")
				}
			}
			b.Destination[0] ^= 1
			if _, err := OpenPersistent(ctx, s.dir, b, s.pin); err == nil {
				t.Fatal("reopened with another binding")
			}
			names, err := os.ReadDir(s.dir)
			must(t, err)
			if len(names) != 1 || names[0].Name() != "outer.git" {
				t.Fatal("unexpected persistent state")
			}
		})
	}
}

func TestReservationModesAreSeparate(t *testing.T) {
	ctx := t.Context()
	lab := fixture(t, gitraw.SHA1)
	if _, err := OpenPersistent(ctx, lab.dir, lab.binding, lab.pin); err == nil {
		t.Fatal("adopted lab pin")
	}
	dir := reservation(t)
	pin, err := CreatePersistent(ctx, dir, lab.binding)
	must(t, err)
	if _, err := Open(ctx, dir, lab.binding, pin); err == nil {
		t.Fatal("adopted persistent pin")
	}
	if _, err := Create(ctx, nestedDir(t), lab.binding); err == nil {
		t.Fatal("lab created a nested repository")
	}
}

func TestPersistentPathRefusals(t *testing.T) {
	ctx := t.Context()
	b := binding(gitraw.SHA1)
	for _, kind := range []string{"missing", "occupied", "public", "writable ancestor", "alias", "ancestor alias", "worktree", "bare", "unclean", "relative"} {
		t.Run(kind, func(t *testing.T) {
			dir := nestedDir(t)
			parent, target := filepath.Dir(dir), dir
			switch kind {
			case "missing":
				target = filepath.Join(dir, "absent")
			case "occupied":
				write(t, filepath.Join(dir, "mine"), "keep")
			case "public":
				must(t, os.Chmod(dir, 0755))
			case "writable ancestor":
				must(t, os.Chmod(parent, 0777))
			case "alias":
				target = dir + "-link"
				must(t, os.Symlink(dir, target))
			case "ancestor alias":
				must(t, os.Symlink(parent, parent+"-link"))
				target = filepath.Join(parent+"-link", filepath.Base(dir))
			case "worktree":
				write(t, filepath.Join(parent, ".git"), "gitdir: elsewhere\n")
			case "bare":
				write(t, filepath.Join(parent, "HEAD"), "ref: refs/heads/another\n")
			case "unclean":
				target += "/."
			case "relative":
				target = "."
			}
			if pin, err := CreatePersistent(ctx, target, b); err == nil || pin != (Identity{}) {
				t.Fatal("unsafe persistent creation")
			}
			if _, err := os.Lstat(filepath.Join(dir, "outer.git")); !os.IsNotExist(err) {
				t.Fatal("wrote to untrusted location")
			}
		})
	}
}

func TestPersistentRechecksBeforeDispatch(t *testing.T) {
	for _, kind := range []string{"hook", "ancestor marker", "ancestor alias", "quarantine"} {
		t.Run(kind, func(t *testing.T) {
			s := persistentFixture(t, gitraw.SHA1)
			ctx := t.Context()
			c := s.client(t)
			marker := filepath.Join(reservation(t), "ran")
			e, err := c.Create(ctx, envelope(outergit.Authorize, "A1"), func(context.Context, outergit.Update) error {
				parent := filepath.Dir(s.dir)
				switch kind {
				case "hook":
					hook := filepath.Join(s.repo(), "hooks/reference-transaction")
					write(t, hook, "#!/bin/sh\necho ran > '"+marker+"'\nexit 1\n")
					must(t, os.Chmod(hook, 0700))
				case "ancestor marker":
					must(t, os.Mkdir(filepath.Join(parent, ".git"), 0700))
				case "ancestor alias":
					must(t, os.Rename(parent, parent+"-real"))
					must(t, os.Symlink(parent+"-real", parent))
				case "quarantine":
					must(t, os.Mkdir(filepath.Join(s.dir, "engram-incoming-stale"), 0700))
				}
				return nil
			})
			if !errors.Is(err, outergit.ErrUncertain) || e.Local.CASAttempted || !e.Local.Closed {
				t.Fatal("changed repository reached Git", err)
			}
			if _, err := OpenPersistent(ctx, s.dir, s.binding, s.pin); err == nil {
				t.Fatal("reopened modified reservation")
			}
			if _, err := c.Transport.Advertise(ctx, c.Binding); err == nil {
				t.Fatal("stale handle advertised")
			}
			if r, err := c.Transport.CompareAndSwap(ctx, e.Update, bytes.NewReader(nil)); err == nil || r.CASAttempted {
				t.Fatal("stale handle updated")
			}
			for _, path := range []string{marker, filepath.Join(s.repo(), c.Ref)} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatal("hook ran or ref moved")
				}
			}
		})
	}
}

func TestPersistentGitIsolation(t *testing.T) {
	ctx := t.Context()
	source := fixture(t, gitraw.SHA1)
	a := start(t, source.client(t))
	pack := source.pack(t, a.Tip, "")
	s := persistentFixture(t, gitraw.SHA1)
	c := s.client(t)
	home := reservation(t)
	marker := filepath.Join(home, "ran")
	must(t, os.WriteFile(filepath.Join(home, "git"), []byte("#!/bin/sh\necho ran > '"+marker+"'\nexit 1\n"), 0700))
	t.Setenv("PATH", home)
	if e, err := c.Create(ctx, envelope(outergit.Authorize, "A1"), allow); !errors.Is(err, outergit.ErrUnavailable) || e.Dispatch != outergit.BeforeHandoff {
		t.Fatal("client prepared a pack with untrusted Git", err)
	}
	// The transport itself only invokes absolute system paths. An
	// already-prepared pack needs neither PATH nor ambient temp storage.
	t.Setenv("TMPDIR", filepath.Join(home, "missing"))
	result, err := c.Transport.CompareAndSwap(ctx, a.Update, bytes.NewReader(pack))
	if err != nil || !result.CASAttempted || !result.Closed {
		t.Fatal("isolated CAS failed", err)
	}
	if _, err := os.Lstat(marker); !os.IsNotExist(err) {
		t.Fatal("ran shadow Git")
	}
}

func TestConcurrentScopedRelease(t *testing.T) {
	for _, format := range []gitraw.ObjectFormat{gitraw.SHA1, gitraw.SHA256} {
		t.Run(string(format), func(t *testing.T) {
			ctx := t.Context()
			s := persistentFixture(t, format)
			packet := func(id string) outergit.Envelope { return envelope(outergit.Data, outergit.ScopedProfile+"\n"+id) }
			_, base, err := s.client(t).PublishScoped(ctx, nil, packet("first"), allow)
			must(t, err)
			type outcome struct {
				prepares int
				proof    outergit.Evidence
				err      error
			}
			start := make(chan struct{})
			results := make(chan outcome, 2)
			for _, name := range []string{"left", "right"} {
				c := s.client(t)
				go func() {
					<-start
					var out outcome
					out.proof, _, out.err = c.PublishScoped(ctx, base, packet(name), func(context.Context, outergit.Update) error {
						out.prepares++
						return nil
					})
					results <- out
				}()
			}
			close(start)
			first, second := <-results, <-results
			if first.err != nil {
				first, second = second, first
			}
			if first.err != nil || first.prepares != 1 || !first.proof.ExactReadback || !first.proof.Local.CASAttempted {
				t.Fatalf("no unique winner: %+v", first)
			}
			if !errors.Is(second.err, outergit.ErrMoved) || !errors.Is(second.err, outergit.ErrChanged) ||
				second.prepares != 0 || second.proof.Dispatch != outergit.BeforeHandoff ||
				!second.proof.Local.Closed || second.proof.Local.CASAttempted {
				t.Fatalf("loser acquired a publication intent: %+v", second)
			}
			latest, err := s.client(t).ObserveScoped(ctx, base.Tip(), base)
			must(t, err)
			if latest.Tip() != first.proof.Tip || len(latest.Entries()) != 2 {
				t.Fatal("wrong accepted branch")
			}
		})
	}
}
