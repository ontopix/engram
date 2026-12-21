//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package offlinepull

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/advisorylock"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/guard"
	"github.com/ontopix/engram/internal/hooks"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/pullflow"
	"github.com/ontopix/engram/internal/syncstate"
)

const note = "topics/why-files.md"
const other = "topics/derived-state.md"

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func privateDir(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	must(t, os.Chmod(root, 0700))
	return root
}

func localGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), systemGit, append([]string{"--no-replace-objects", "--no-lazy-fetch", "--no-optional-locks", "-c", "core.hooksPath=/dev/null", "-c", "maintenance.auto=false", "-c", "gc.auto=0", "-c", "protocol.allow=never"}, args...)...)
	cmd.Dir = root
	cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ALLOW_PROTOCOL=", "GIT_ATTR_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Synthetic", "GIT_COMMITTER_NAME=Synthetic", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_EMAIL=test@example.invalid",
		"GIT_AUTHOR_DATE=2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func read(t *testing.T, root, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, name))
	must(t, err)
	return b
}

func appendText(t *testing.T, root, name, body string) {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(root, name), append(read(t, root, name), []byte("\n"+body+"\n")...), 0644))
}

func commit(t *testing.T, root, subject string) gitraw.OID {
	t.Helper()
	localGit(t, root, "add", "--all")
	localGit(t, root, "commit", "--no-gpg-sign", "-qm", subject)
	r, err := gitraw.Discover(t.Context(), root)
	must(t, err)
	return *r.Head
}

type fixture struct {
	root, src          string
	base               gitraw.OID
	codec              bundle.Codec
	received, exported *bundle.Verified
	target             Target
	bridge             Bridge
}

func newFixture(t *testing.T, format gitraw.ObjectFormat, writer bool) *fixture {
	t.Helper()
	t.Setenv("PATH", "/usr/bin:/bin")
	f := &fixture{root: privateDir(t), src: privateDir(t), codec: bundle.Codec{Scratch: privateDir(t), Limits: bundle.SyntheticLimits()}}
	localGit(t, f.src, "init", "--quiet", "--template=", "--object-format="+string(format), "-b", "main")
	must(t, os.CopyFS(f.src, os.DirFS("../../../examples/minimal")))
	f.base = commit(t, f.src, "base")
	must(t, os.CopyFS(f.root, os.DirFS(f.src)))
	// Writer provisioning is confined to this second disposable fixture.
	local := pullflow.EncryptedLab{}
	if writer {
		localGit(t, f.root, "config", "--local", "user.name", "Synthetic Writer")
		localGit(t, f.root, "config", "--local", "user.email", "writer@example.invalid")
		repo, err := gitraw.Discover(t.Context(), f.root)
		must(t, err)
		_, err = guard.Install(t.Context(), repo)
		must(t, err)
		local.Registry, err = hooks.NewRegistry(filepath.Join(privateDir(t), "trust.json"))
		must(t, err)
	}
	outer := gitraw.SHA256
	if format == gitraw.SHA256 {
		outer = gitraw.SHA1
	}
	f.target = Target{Root: f.root, Branch: "refs/heads/main", Original: f.base, Checkpoint: evidence.Checkpoint{
		Binding:  evidence.Binding{Channel: strings.Repeat("a", 32), Root: strings.Repeat("b", 64), Destination: strings.Repeat("c", 64), Ref: "refs/heads/outer", Inner: string(format), Outer: string(outer)},
		Revision: 1, Epoch: 1, Sequence: 2, Policy: strings.Repeat("d", 64),
	}}
	confirm := func(_ context.Context, d Decision) error {
		held, _, err := advisorylock.Inspect(syncstate.OperationLockPath(filepath.Join(f.root, ".git")))
		if err != nil || !held || d.Target != f.target || d.Index == [32]byte{} {
			t.Fatal("unlocked or unbound decision")
		}
		return nil
	}
	f.bridge = Bridge{Local: local, Authorize: confirm, Guard: confirm, Final: confirm}
	f.receive(t, f.base)
	return f
}

// Exercise the real bundle round trip using only an in-memory synthetic
// stand-in for the private framing provider. No keys or transport.
func (f *fixture) receive(t *testing.T, tip gitraw.OID) {
	t.Helper()
	ctx := t.Context()
	c := &f.target.Checkpoint
	binding := bundle.Binding{Channel: c.Channel, Policy: c.Policy, Writer: strings.Repeat("e", 64)}
	var base gitraw.OID
	if f.received != nil {
		base = f.received.Range().Tip
	}
	v, err := f.codec.Export(ctx, f.src, base, tip)
	must(t, err)
	var plain []byte
	sealed, err := f.codec.Seal(ctx, v, binding, func(_ context.Context, r io.Reader, w io.Writer) error {
		var err error
		plain, err = io.ReadAll(r)
		if err != nil {
			return err
		}
		_, err = w.Write(make([]byte, len(plain)+1))
		return err
	})
	must(t, err)
	opened, err := f.codec.Open(ctx, binding, sealed.Parts, func(_ context.Context, r io.Reader, w io.Writer) error {
		if _, err := io.Copy(io.Discard, r); err != nil {
			return err
		}
		_, err := w.Write(plain)
		return err
	})
	must(t, err)
	f.exported = v
	f.received, err = f.codec.Verify(ctx, opened, f.received, nil)
	must(t, err)
	f.target.OperationID = sealed.OperationID()
	f.target.Span = v.Range()
	c.Sequence++
	digit := string(rune('0' + c.Sequence))
	c.Commit = strings.Repeat(digit, gitraw.ObjectFormat(c.Outer).HexWidth())
	c.Record = strings.Repeat(digit, 64)
	c.Tip = tip.String()
}

func (f *fixture) change(t *testing.T, local string) {
	t.Helper()
	if local != "" {
		appendText(t, f.root, local, "Local")
		f.target.Original = commit(t, f.root, "local")
	}
	appendText(t, f.src, note, "Incoming")
	f.receive(t, commit(t, f.src, "incoming"))
}

func (f *fixture) run(t *testing.T, action Action, replay [32]byte, want string) Result {
	t.Helper()
	result, err := f.bridge.Run(t.Context(), action, f.target, f.received, replay)
	if err != nil || result.State != want {
		t.Fatalf("%s = %q, %v, want %q", action, result.State, err, want)
	}
	return result
}

func (f *fixture) clean(t *testing.T, tip gitraw.OID) {
	t.Helper()
	store, err := managedread.Open(t.Context(), f.root)
	must(t, err)
	r := store.Repository()
	must(t, pullflow.RequireIdle(r))
	if status := localGit(t, f.root, "status", "--porcelain"); r.HeadRef != f.target.Branch || *r.Head != tip || status != "" {
		t.Fatalf("unexpected branch %q, tip match %t, status %q", r.HeadRef, *r.Head == tip, status)
	}
	audit, err := store.AuditAccepted(t.Context())
	must(t, err)
	if !audit.Raw.Complete || audit.Validation.HasErrors() {
		t.Fatal("incomplete accepted history")
	}
	if _, err := os.Lstat(filepath.Join(r.GitDir, "FETCH_HEAD")); !os.IsNotExist(err) {
		t.Fatal("unexpected acquisition metadata")
	}
}

func (f *fixture) untouched(t *testing.T, before []byte) {
	t.Helper()
	if !bytes.Equal(before, read(t, f.root, ".git/index")) {
		t.Fatal("index changed")
	}
	r, err := gitraw.Discover(t.Context(), f.root)
	must(t, err)
	if r.HeadRef != f.target.Branch || *r.Head != f.target.Original {
		t.Fatal("original branch moved")
	}
	if _, err := r.ReadObject(t.Context(), f.target.Span.Tip); !errors.Is(err, gitraw.ErrMissingObject) {
		t.Fatal("incoming tip was imported")
	}
	if _, err := os.Lstat(filepath.Join(r.GitDir, "engram", "replay", "plan-v1.json")); !os.IsNotExist(err) {
		t.Fatal("unexpected replay plan")
	}
}
