//go:build darwin && arm64 && !ios

package bindinggate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func denied(t *testing.T, err error) {
	t.Helper()
	if _, ok := err.(Error); !ok {
		t.Fatal("expected closed failure category")
	}
}

func privateDir(t *testing.T) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	must(t, os.Chmod(path, 0700))
	return path
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/usr/bin/git", append([]string{
		"--no-lazy-fetch", "--no-replace-objects", "--no-optional-locks",
		"-c", "core.hooksPath=/dev/null", "-c", "maintenance.auto=false", "-c", "gc.auto=0", "-c", "core.fsmonitor=false", "-c", "protocol.allow=never",
	}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=",
		"GIT_AUTHOR_NAME=E7", "GIT_COMMITTER_NAME=E7", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_EMAIL=test@example.invalid"}
	out, err := cmd.Output()
	must(t, err)
	return strings.TrimSpace(string(out))
}

func commit(t *testing.T, path string) string {
	t.Helper()
	git(t, path, "add", "--all")
	git(t, path, "commit", "--no-gpg-sign", "--allow-empty", "-qm", "synthetic private message")
	return git(t, path, "rev-parse", "HEAD")
}

func snapshot(t *testing.T, path string) [32]byte {
	t.Helper()
	h := sha256.New()
	must(t, filepath.WalkDir(path, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%q %s %d\n", name, info.Mode(), info.ModTime().UnixNano())
		if !info.IsDir() {
			data, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			h.Write(data)
		}
		return nil
	}))
	return [32]byte(h.Sum(nil))
}

var privateErr = errors.New("private provider details")

// Distinct storage and anchor views, with atomic updates and fault injection.
type vault struct {
	mu    sync.Mutex
	raw   []byte
	seal  datajournal.Seal
	fault string
}

type anchor struct{ *vault }

func (a anchor) Load(ctx context.Context) (datajournal.Seal, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fault == "anchor" {
		return datajournal.Seal{}, privateErr
	}
	return a.seal, ctx.Err()
}
func (v *vault) Load(ctx context.Context) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.fault == "load" {
		return nil, privateErr
	}
	return bytes.Clone(v.raw), ctx.Err()
}
func (v *vault) CompareAndSwap(ctx context.Context, old, next datajournal.Seal, raw []byte) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if ctx.Err() != nil || old != v.seal || v.fault == "write" ||
		next.Generation != old.Generation+1 || sha256.Sum256(raw) != next.Digest ||
		old.Generation > 0 && sha256.Sum256(v.raw) != old.Digest {
		return privateErr
	}
	v.raw, v.seal = bytes.Clone(raw), next
	if v.fault == "lost-reply" {
		return privateErr
	}
	if v.fault == "torn" {
		v.raw = nil
	}
	return nil
}

type host struct {
	pin          Pin
	routes       []Route
	now          int64
	last         Check
	deny         Step
	during       func(Check)
	checked      int
	failProvider bool
}

func (h *host) Now(ctx context.Context) (int64, error) { return h.now, ctx.Err() }
func (h *host) Resolve(ctx context.Context, alias string) ([]Route, error) {
	if alias != h.pin.Alias {
		return nil, privateErr
	}
	return h.routes, ctx.Err()
}
func (h *host) Authorize(ctx context.Context, c Check) error {
	if c.Pin != h.pin || c.Step == h.deny {
		return privateErr
	}
	h.last = c
	if h.during != nil {
		h.during(c)
	}
	return ctx.Err()
}
func (h *host) provider(ctx context.Context, p Pin) error {
	h.checked++
	if h.failProvider || p != h.pin {
		return privateErr
	}
	return ctx.Err()
}

type fixture struct {
	g   Gate
	h   *host
	v   *vault
	tip string
}

func hash(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

func newFixture(t *testing.T, format string) *fixture {
	t.Helper()
	path := filepath.Join(privateDir(t), "synthetic")
	must(t, os.Mkdir(path, 0700))
	git(t, path, "init", "-q", "--template=", "--object-format="+format, "-b", "team/local")
	must(t, os.WriteFile(filepath.Join(path, "note.md"), []byte("synthetic\n"), 0600))
	tip := commit(t, path)
	local, err := checkout.DestinationID(path)
	must(t, err)
	// No outer repository is ever accessed. This path is an opaque input.
	bare := "/private/tmp/unused-e7-reservation"
	b := evidence.Binding{Channel: hash("channel")[:32], Root: hash("admin"), Destination: hash(bare),
		Ref: "refs/heads/outer", Inner: format, Outer: "sha256"}
	pin := Pin{Host: hash("host"), Profile: wire.Profile, Alias: "vault", Path: path,
		Target:   datajournal.Pin{Binding: b, Checkout: local, Branch: "refs/heads/team/local"},
		Identity: localbare.Identity(sha256.Sum256([]byte("test reservation")))}
	h := &host{pin: pin, now: 100, routes: []Route{{Binding: b, Identity: pin.Identity, Fetch: bare, Publish: bare}}}
	v := &vault{}
	return &fixture{g: Gate{Pin: pin, Host: h, Store: v, Anchor: anchor{v}, Provider: h.provider}, h: h, v: v, tip: tip}
}

func (f *fixture) request(mode Mode, action Action) Request {
	r := Request{ID: hash(string(mode) + "/" + string(action)), Mode: mode, Action: action, Expires: 200, Tip: f.tip}
	if mode == Guarded {
		r.Decision = hash("decision")[:32]
	}
	return r
}

func (f *fixture) enroll(t *testing.T, mode Mode) Request {
	t.Helper()
	r := f.request(mode, Synchronize)
	must(t, f.g.Bind(t.Context(), r.Tip))
	must(t, f.g.Grant(t.Context(), r))
	must(t, f.g.Preflight(t.Context(), r))
	return r
}
