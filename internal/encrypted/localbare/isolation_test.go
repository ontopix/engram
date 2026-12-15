//go:build (darwin && arm64) || (linux && (amd64 || arm64))

package localbare

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/gitraw"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, data string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0700))
	must(t, os.WriteFile(path, []byte(data), 0600))
}

func TestReservationAndPin(t *testing.T) {
	ctx := t.Context()
	b := binding(gitraw.SHA1)
	dir := reservation(t)
	write(t, filepath.Join(dir, "occupied"), "keep")
	if _, err := Create(ctx, dir, b); !errors.Is(err, outergit.ErrChanged) {
		t.Fatal("nonempty directory adopted")
	}
	if data, err := os.ReadFile(filepath.Join(dir, "occupied")); err != nil || string(data) != "keep" {
		t.Fatal("existing data modified")
	}
	foreign := reservation(t)
	must(t, initialize(ctx, foreign, b.Format))
	if _, err := Create(ctx, foreign, b); err == nil {
		t.Fatal("existing bare adopted")
	}
	unsafe := reservation(t)
	must(t, os.Chmod(unsafe, 0755))
	if _, err := Create(ctx, unsafe, b); err == nil {
		t.Fatal("unprotected reservation")
	}
	empty := reservation(t)
	link := empty + "-alias"
	must(t, os.Symlink(empty, link))
	t.Cleanup(func() { must(t, os.Remove(link)) })
	for _, path := range []string{link, empty + "/.", filepath.Join(empty, "nested"), "relative", "file:///synthetic"} {
		if _, err := Create(ctx, path, b); err == nil {
			t.Fatal("alias or alternate location")
		}
	}
	for _, ref := range []string{"HEAD", "refs/tags/no", "refs/heads/", "refs/heads/../bad", "refs/heads/.hidden", "refs/heads/a.lock", "refs/heads/a\nb", "refs/heads/" + strings.Repeat("x", 513)} {
		bad := b
		bad.Ref = ref
		if _, err := Create(ctx, empty, bad); !errors.Is(err, outergit.ErrInvalid) {
			t.Fatal("invalid binding accepted")
		}
	}
	s := fixture(t, b.Format)
	if _, err := Create(ctx, s.dir, b); err == nil {
		t.Fatal("destination reinitialized")
	}
	other := fixture(t, b.Format)
	for _, pin := range []Identity{{}, other.pin} {
		if _, err := Open(ctx, s.dir, b, pin); err == nil {
			t.Fatal("wrong pin accepted")
		}
	}
	for _, change := range []func(*outergit.Binding){
		func(b *outergit.Binding) { b.Destination[0] ^= 1 },
		func(b *outergit.Binding) { b.Ref = "refs/heads/other" },
		func(b *outergit.Binding) { b.Format = gitraw.SHA256 },
	} {
		bad := b
		change(&bad)
		if _, err := Open(ctx, s.dir, bad, s.pin); err == nil {
			t.Fatal("binding substitution at open")
		}
		if _, err := s.Advertise(ctx, bad); err == nil {
			t.Fatal("binding substitution at use")
		}
	}
	// A byte-equivalent fresh bare at exactly the same path has a
	// different physical identity.
	stale := s.client(t)
	must(t, os.Rename(s.repo(), filepath.Join(empty, "moved")))
	must(t, os.Rename(other.repo(), s.repo()))
	if _, err := stale.Transport.Advertise(ctx, b); !errors.Is(err, outergit.ErrChanged) {
		t.Fatal("replacement accepted", err)
	}
}

func TestClosedLayoutOnEveryOperation(t *testing.T) {
	for name, mutate := range map[string]func(*testing.T, store, outergit.Evidence){
		"alternate": func(t *testing.T, s store, _ outergit.Evidence) {
			write(t, filepath.Join(s.repo(), "objects/info/alternates"), "/synthetic\n")
		},
		"remote alternate": func(t *testing.T, s store, _ outergit.Evidence) {
			write(t, filepath.Join(s.repo(), "objects/info/http-alternates"), "synthetic\n")
		},
		"redirect": func(t *testing.T, s store, _ outergit.Evidence) {
			write(t, filepath.Join(s.repo(), "commondir"), "../other\n")
		},
		"config": func(t *testing.T, s store, _ outergit.Evidence) {
			write(t, filepath.Join(s.repo(), "config"), "[include]\n path = private\n")
		},
		"HEAD": func(t *testing.T, s store, _ outergit.Evidence) {
			write(t, filepath.Join(s.repo(), "HEAD"), "ref: refs/heads/substitute\n")
		},
		"hook": func(t *testing.T, s store, _ outergit.Evidence) {
			write(t, filepath.Join(s.repo(), "hooks/reference-transaction"), "synthetic")
		},
		"symbolic": func(t *testing.T, s store, e outergit.Evidence) {
			write(t, filepath.Join(s.repo(), e.Ref), "ref: refs/heads/other\n")
		},
		"missing": func(t *testing.T, s store, e outergit.Evidence) { must(t, os.Remove(filepath.Join(s.repo(), e.Ref))) },
		"hidden": func(t *testing.T, s store, e outergit.Evidence) {
			write(t, filepath.Join(s.repo(), "refs/heads/.hidden"), e.Tip+"\n")
		},
		"tag": func(t *testing.T, s store, e outergit.Evidence) {
			write(t, filepath.Join(s.repo(), "refs/tags/tag"), e.Tip+"\n")
		},
		"packed": func(t *testing.T, s store, e outergit.Evidence) {
			write(t, filepath.Join(s.repo(), "packed-refs"), e.Tip+" refs/heads/other\n")
		},
		"promisor": func(t *testing.T, s store, _ outergit.Evidence) {
			write(t, filepath.Join(s.repo(), "objects/pack/file.promisor"), "x")
		},
		"shallow": func(t *testing.T, s store, e outergit.Evidence) {
			write(t, filepath.Join(s.repo(), "shallow"), e.Tip+"\n")
		},
		"hard link": func(t *testing.T, s store, e outergit.Evidence) {
			must(t, os.Link(loosePath(s.repo(), e.Tip), filepath.Join(reservation(t), "link")))
		},
		"symlink": func(t *testing.T, s store, e outergit.Evidence) {
			path := loosePath(s.repo(), e.Tip)
			target := filepath.Join(reservation(t), "object")
			must(t, os.Rename(path, target))
			must(t, os.Symlink(target, path))
		},
		"public": func(t *testing.T, s store, _ outergit.Evidence) { must(t, os.Chmod(s.repo(), 0755)) },
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			s := fixture(t, gitraw.SHA1)
			c := s.client(t)
			a := start(t, c)
			mutate(t, s, a)
			if _, err := Open(ctx, s.dir, c.Binding, s.pin); err == nil {
				t.Fatal("reopened")
			}
			if ad, err := c.Transport.Advertise(ctx, c.Binding); err == nil || ad.VerifiedEmpty {
				t.Fatal("advertised")
			}
			if r, err := c.Transport.Objects(ctx, c.Binding, a.Tip); err == nil || r != nil {
				t.Fatal("read")
			}
			u := a.Update
			u.Expected = a.Tip
			if local, err := c.Transport.CompareAndSwap(ctx, u, bytes.NewReader(nil)); !errors.Is(err, outergit.ErrChanged) || local.CASAttempted {
				t.Fatal("unsafe update", err)
			}
		})
	}
}

var markers = []string{"secret/path.md", "private body", "\x00\xffbinary fixture", "schema-private@v1", "private author", "private message", "0123456789abcdef0123456789abcdef01234567"}

func assertClean(t *testing.T, data string, extra ...string) {
	t.Helper()
	for _, marker := range append(markers, extra...) {
		if strings.Contains(data, marker) {
			t.Fatal("private or premature material detected")
		}
	}
}

func TestIsolatedGitAndReachability(t *testing.T) {
	ctx := t.Context()
	foreign := fixture(t, gitraw.SHA1)
	oid := strings.TrimSpace(foreign.git(t, strings.Join(markers, "\n"), "hash-object", "-w", "--stdin"))
	positive := foreign.git(t, "", "cat-file", "--batch-all-objects", "--batch")
	for _, marker := range markers {
		if !strings.Contains(positive, marker) {
			t.Fatal("missed positive control")
		}
	}
	home := reservation(t)
	cfg, trace := filepath.Join(home, "config"), filepath.Join(home, "trace")
	write(t, cfg, "[invalid\n")
	for key, value := range map[string]string{
		"HOME": home, "XDG_CONFIG_HOME": home, "GIT_CONFIG_GLOBAL": cfg, "GIT_CONFIG_SYSTEM": cfg,
		"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "include.path", "GIT_CONFIG_VALUE_0": cfg,
		"GIT_DIR": foreign.repo(), "GIT_COMMON_DIR": foreign.repo(), "GIT_WORK_TREE": home,
		"GIT_OBJECT_DIRECTORY": filepath.Join(foreign.repo(), "objects"), "GIT_ALTERNATE_OBJECT_DIRECTORIES": filepath.Join(foreign.repo(), "objects"),
		"GIT_TRACE": trace, "GIT_TRACE2_EVENT": trace, "GIT_TEMPLATE_DIR": home, "GIT_EXEC_PATH": home,
		"GIT_ALLOW_PROTOCOL": "file", "GIT_DEFAULT_HASH": "sha256", "GIT_ASKPASS": cfg, "AGE_PLUGIN_PATH": home,
	} {
		t.Setenv(key, value)
	}
	s := fixture(t, gitraw.SHA1)
	c := s.client(t)
	a := start(t, c)
	assertClean(t, s.git(t, "", "cat-file", "--batch-all-objects", "--batch"), "opaque-ring-", "opaque-directory-", "opaque-data-")
	g := pair(t, c, a)
	assertClean(t, s.git(t, "", "cat-file", "--batch-all-objects", "--batch"), oid)
	if _, err := os.Lstat(trace); !os.IsNotExist(err) {
		t.Fatal("ambient trace used")
	}
	if foreign.git(t, "", "cat-file", "--batch-all-objects", "--batch") != positive {
		t.Fatal("foreign database touched")
	}
	// Model an unreachable object left after an interrupted transfer.
	dangling := strings.TrimSpace(s.git(t, "opaque-orphan", "hash-object", "-w", "--stdin"))
	r, err := s.client(t).Transport.Objects(ctx, c.Binding, g.Tip)
	must(t, err)
	data, err := io.ReadAll(r)
	must(t, err)
	must(t, r.Close())
	assertClean(t, string(data), dangling, "opaque-orphan")
	if _, err := s.Objects(ctx, c.Binding, dangling); !errors.Is(err, outergit.ErrChanged) {
		t.Fatal("arbitrary object request accepted")
	}
	if tip, err := s.client(t).Observe(ctx, a.Tip); err != nil || tip != g.Tip {
		t.Fatal("unreachable object broke readback", err)
	}
	occupied := fixture(t, gitraw.SHA1)
	occupied.git(t, "orphan", "hash-object", "-w", "--stdin")
	if ad, err := occupied.Advertise(ctx, occupied.binding); err == nil || ad.VerifiedEmpty {
		t.Fatal("unreferenced object considered empty")
	}
}

func TestMovedBeforeDispatch(t *testing.T) {
	s := fixture(t, gitraw.SHA1)
	c := s.client(t)
	e, err := c.Create(t.Context(), envelope(outergit.Authorize, "A1"), func(context.Context, outergit.Update) error {
		write(t, filepath.Join(s.repo(), "objects/info/alternates"), "/synthetic\n")
		return nil
	})
	if !errors.Is(err, outergit.ErrUncertain) || e.Dispatch != outergit.TransferPossible || e.Local.CASAttempted || !e.Local.Closed {
		t.Fatal("late substitution reached Git", err)
	}
}

func TestRejectInvalidStoredEdges(t *testing.T) {
	s := fixture(t, gitraw.SHA256)
	c := s.client(t)
	a := start(t, c)
	g := pair(t, c, a)
	blob := strings.TrimSpace(s.git(t, "opaque", "hash-object", "-w", "--stdin"))
	write(t, filepath.Join(s.repo(), c.Ref), blob+"\n")
	if r, err := s.Objects(t.Context(), c.Binding, blob); !errors.Is(err, outergit.ErrInvalid) || r != nil {
		t.Fatal("read from a non-commit ref")
	}
	write(t, filepath.Join(s.repo(), c.Ref), g.Tip+"\n")
	path := loosePath(s.repo(), g.Tip)
	data, err := os.ReadFile(loosePath(s.repo(), a.Tip))
	must(t, err)
	must(t, os.Remove(path))
	must(t, os.WriteFile(path, data, 0400))
	if r, err := s.Objects(t.Context(), c.Binding, g.Tip); !errors.Is(err, outergit.ErrInvalid) || r != nil {
		t.Fatal("traversed substituted commit")
	}
}
