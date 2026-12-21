//go:build darwin && arm64 && !ios && ed25519lab

package sharedview_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/install"
	"github.com/ontopix/engram/internal/encrypted/sharedview"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

const (
	name    = "private-e7.bin"
	content = "synthetic body\x00\xff"
	message = "private synthetic change"
)

var failure = errors.New("private provider detail: " + name)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("laboratory operation failed (%T)", err)
	}
}

func want(t *testing.T, got, expected error) {
	t.Helper()
	if got != expected {
		t.Fatalf("got %s, expected %s", sharedview.Public(got), sharedview.Public(expected))
	}
}

func private(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/private/tmp", "engram-e7-")
	must(t, err)
	t.Cleanup(func() { must(t, os.RemoveAll(dir)) })
	return dir
}

func hash(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

type slot struct {
	mu   sync.Mutex
	seal clonejournal.Seal
}

func (s *slot) Load(ctx context.Context) (clonejournal.Seal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seal, ctx.Err()
}

func (s *slot) CompareAndSwap(ctx context.Context, old, next clonejournal.Seal) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil || s.seal != old || next.Generation != old.Generation+1 {
		return failure
	}
	s.seal = next
	return nil
}

func git(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/usr/bin/git", append([]string{"--no-lazy-fetch", "--no-replace-objects", "--no-optional-locks",
		"-c", "core.hooksPath=/dev/null", "-c", "protocol.allow=never", "-c", "maintenance.auto=false"}, args...)...)
	cmd.Dir = root
	cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1",
		"GIT_ALLOW_PROTOCOL=", "GIT_TERMINAL_PROMPT=0", "GIT_AUTHOR_NAME=E7", "GIT_COMMITTER_NAME=E7",
		"GIT_AUTHOR_EMAIL=author@example.invalid", "GIT_COMMITTER_EMAIL=author@example.invalid"}
	out, err := cmd.Output()
	must(t, err)
	return strings.TrimSpace(string(out))
}

type fixture struct {
	source, clone, tree string
	j                   clonejournal.Journal
	c                   *sharedview.Controller
	clock, expires      int64
	local               gitraw.OID
	r                   sharedview.Received
	export              string
	deny                sharedview.Action
	hook                func(sharedview.Request)
	calls               int
}

func (f *fixture) approve(ctx context.Context, q sharedview.Request) (sharedview.Approval, error) {
	if f.hook != nil {
		f.hook(q)
	}
	if q.Pin != f.j.Pin || q.Generation == 0 || q.Action == f.deny {
		return sharedview.Approval{}, failure
	}
	switch q.Action {
	case sharedview.Export:
		id, err := checkout.DestinationID(f.export)
		if err != nil || q.Destination != f.export || q.DestinationID != id {
			return sharedview.Approval{}, failure
		}
	case sharedview.Inspect, sharedview.Read, sharedview.Observe:
		if q.Destination != "" || q.DestinationID != "" {
			return sharedview.Approval{}, failure
		}
	default:
		return sharedview.Approval{}, failure
	}
	return sharedview.Approval{Expires: f.expires, LocalTip: f.local}, ctx.Err()
}

// The positive tests inject the outer verification result at the same
// boundary as Reader.Receive. Exercise real private age packages, complete
// bundle audits, protected disk generations and an actual installed clone.
func laboratory(t *testing.T, inner string) *fixture {
	t.Helper()
	if os.Getenv("ENGRAM_TEST_NATIVE_CROSS") != "1" {
		t.Skip("requires explicit native laboratory opt-in")
	}
	t.Setenv("PATH", "/usr/bin:/bin")
	ctx := t.Context()
	f := &fixture{source: private(t), clone: filepath.Join(private(t), "reader"), clock: 100, expires: 600}
	git(t, f.source, "init", "-q", "--template=", "--object-format="+inner, "-b", "local")
	must(t, os.CopyFS(f.source, os.DirFS("../../../examples/minimal")))
	must(t, os.WriteFile(filepath.Join(f.source, name), []byte(content), 0700))
	git(t, f.source, "add", "--all")
	git(t, f.source, "commit", "--no-gpg-sign", "-qm", message)
	tip, err := gitraw.ParseOID(gitraw.ObjectFormat(inner), git(t, f.source, "rev-parse", "HEAD"))
	must(t, err)
	f.tree = git(t, f.source, "rev-parse", "HEAD^{tree}")
	outer := "sha256"
	if inner == "sha256" {
		outer = "sha1"
	}
	b := evidence.Binding{Channel: hash("channel")[:32], Root: hash("root"), Destination: hash("endpoint"), Ref: "refs/heads/outer", Inner: inner, Outer: outer}
	h := evidence.Checkpoint{Binding: b, Sequence: 3, Commit: hash("D1")[:gitraw.ObjectFormat(outer).HexWidth()], Record: hash("data"),
		Policy: hash("policy"), Revision: 1, Epoch: 1, Tip: tip.String()}
	dir, err := checkout.DestinationID(f.clone)
	must(t, err)
	pin := clonejournal.Pin{Binding: b, Branch: "refs/heads/local", Checkout: dir, Approval: hash("invitation"), Minimum: h,
		Grant: evidence.Grant{Recipient: hash("reader"), Access: "reader"}}
	f.j = clonejournal.Journal{Pin: pin, Dir: private(t), Anchor: &slot{}, Now: func(ctx context.Context) (int64, error) { return f.clock, ctx.Err() }}
	_, err = f.j.Create(ctx, func(ctx context.Context, p clonejournal.Pin) error {
		if p != pin {
			return failure
		}
		return ctx.Err()
	})
	must(t, err)
	f.c = sharedview.New(f.j, f.approve)
	f.r = sharedview.Received{Checkpoint: h, Digest: hash("audit"), Expires: 500}
	f.r.Data = f.data(t, tip, nil)
	return f
}

func (f *fixture) data(t *testing.T, tip gitraw.OID, prior *bundle.Verified) *bundle.Verified {
	t.Helper()
	ctx := t.Context()
	age, err := ageprovider.Open(ctx, os.Getenv("ENGRAM_TEST_AGE_DIR"))
	must(t, err)
	key, recipient, err := age.Generate(ctx)
	must(t, err)
	defer clear(key)
	codec := bundle.Codec{Scratch: private(t), Limits: bundle.SyntheticLimits()}
	var base gitraw.OID
	if prior != nil {
		base = prior.Range().Tip
	}
	raw, err := codec.Export(ctx, f.source, base, tip)
	must(t, err)
	bind := bundle.Binding{Channel: f.j.Pin.Channel, Policy: f.r.Checkpoint.Policy, Writer: hash("writer")}
	sealed, err := codec.Seal(ctx, raw, bind, func(ctx context.Context, in io.Reader, out io.Writer) error {
		b, e := age.Encrypt(ctx, ageprovider.Data, []string{recipient}, io.NopCloser(in))
		if e != nil {
			return e
		}
		_, e = out.Write(b)
		return e
	})
	must(t, err)
	opened, err := codec.Open(ctx, bind, sealed.Parts, func(ctx context.Context, in io.Reader, out io.Writer) error {
		b, e := age.Decrypt(ctx, ageprovider.Data, 1, key, io.NopCloser(in))
		if e != nil {
			return e
		}
		defer clear(b)
		_, e = out.Write(b)
		return e
	})
	must(t, err)
	verified, err := codec.Verify(ctx, opened, prior, nil)
	must(t, err)
	return verified
}

func (f *fixture) receive(ctx context.Context, j clonejournal.Journal, g uint64) (clonejournal.State, sharedview.Received, error) {
	f.calls++
	r := f.r
	next, err := j.Receive(ctx, g, func(_ context.Context, floor wire.RestrictiveFloor, _ clonejournal.Keep) (clonejournal.Audit, error) {
		a := clonejournal.Audit{Floor: r.Checkpoint, Head: r.Checkpoint, Digest: r.Digest, PolicyExpires: r.Expires}
		if floor.OID != r.Checkpoint.Commit {
			a.Floor = f.j.Pin.Minimum
			a.Tail = []clonejournal.Link{{Kind: wire.Data, Commit: r.Checkpoint.Commit, Record: r.Checkpoint.Record, Parent: floor.OID, Previous: floor.ID}}
		}
		return a, nil
	})
	return next, r, err
}

func (f *fixture) refresh(t *testing.T) sharedview.View {
	t.Helper()
	v, err := f.c.Refresh(t.Context(), f.receive)
	must(t, err)
	return v
}

func (f *fixture) install(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	s, err := f.j.Read(ctx)
	must(t, err)
	a := install.Approval{Pin: f.j.Pin, Observed: s.Observed, Destination: f.clone, Attempt: hash("install")[:32],
		Operation: f.r.Data.OperationID(), Range: f.r.Data.Range(), Expires: 400}
	_, err = install.Install(ctx, f.j, s.Generation, f.r.Data, a, func(ctx context.Context) (install.Approval, error) { return a, ctx.Err() })
	must(t, err)
	f.local = f.r.Data.Range().Tip
}
