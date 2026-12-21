//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package install

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func privateDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	must(t, os.Chmod(dir, 0700))
	return dir
}

func missing(t *testing.T, name string) {
	t.Helper()
	if _, err := os.Lstat(name); !os.IsNotExist(err) {
		t.Fatal("unexpected file or directory")
	}
}

func git(t *testing.T, dir string, args ...string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"--no-lazy-fetch", "--no-replace-objects",
		"--no-optional-locks", "-c", "core.hooksPath=" + os.DevNull, "-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_ALLOW_PROTOCOL=",
		"GIT_ATTR_NOSYSTEM=1", "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid",
		"GIT_AUTHOR_DATE=2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z"}
	out, err := cmd.Output()
	must(t, err)
	return out
}

func hash(label string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(label))) }

var privateFailure = errors.New("private provider details")

// One synthetic slot per test. The tests exercise only serialized calls.
type slot struct {
	seal      clonejournal.Seal
	failAfter uint64
}

func (s *slot) Load(context.Context) (clonejournal.Seal, error) { return s.seal, nil }

func (s *slot) CompareAndSwap(_ context.Context, old, next clonejournal.Seal) error {
	if s.seal != old || old.Generation+1 != next.Generation {
		return privateFailure
	}
	s.seal = next
	if next.Generation == s.failAfter {
		return privateFailure
	}
	return nil
}

// As in checkout, exercise the bundle boundary with an in-memory recording
// provider. No cryptographic or enrollment operation is performed here.
func receive(t *testing.T, format gitraw.ObjectFormat, incremental bool) *bundle.Verified {
	t.Helper()
	ctx, dir := t.Context(), privateDir(t)
	git(t, dir, "init", "--quiet", "--template=", "--object-format="+string(format), "--initial-branch=source")
	must(t, os.CopyFS(dir, os.DirFS("../../../examples/minimal")))
	codec := bundle.Codec{Scratch: privateDir(t), Limits: bundle.SyntheticLimits()}
	b := bundle.Binding{Channel: hash("channel")[:32], Policy: hash("policy"), Writer: hash("writer")}
	var base gitraw.OID
	var received *bundle.Verified
	commit := func() {
		git(t, dir, "add", "--all")
		git(t, dir, "commit", "--no-gpg-sign", "-m", "synthetic")
		tip, err := gitraw.ParseOID(format, strings.TrimSpace(string(git(t, dir, "rev-parse", "HEAD"))))
		must(t, err)
		exported, err := codec.Export(ctx, dir, base, tip)
		must(t, err)
		var plain bytes.Buffer
		sealed, err := codec.Seal(ctx, exported, b, func(_ context.Context, in io.Reader, out io.Writer) error {
			if _, err := io.Copy(&plain, in); err != nil {
				return err
			}
			_, err := out.Write(make([]byte, plain.Len()+1))
			return err
		})
		must(t, err)
		opened, err := codec.Open(ctx, b, sealed.Parts, func(_ context.Context, in io.Reader, out io.Writer) error {
			if _, err := io.Copy(io.Discard, in); err != nil {
				return err
			}
			_, err := io.Copy(out, &plain)
			return err
		})
		must(t, err)
		received, err = codec.Verify(ctx, opened, received, nil)
		must(t, err)
		base = tip
	}
	commit()
	if incremental {
		must(t, os.WriteFile(filepath.Join(dir, "bytes.bin"), []byte{0, 1, 255}, 0644))
		commit()
	}
	return received
}

func clock(context.Context) (int64, error) { return 100, nil }

func fixture(t *testing.T, v *bundle.Verified) (clonejournal.Journal, uint64, Approval) {
	t.Helper()
	ctx := t.Context()
	dest := filepath.Join(privateDir(t), "local store")
	id, err := checkout.DestinationID(dest)
	must(t, err)
	b := evidence.Binding{Channel: hash("channel")[:32], Root: hash("root"), Destination: hash("endpoint"),
		Ref: "refs/heads/outer", Inner: string(v.Range().Format()), Outer: "sha1"}
	head := evidence.Checkpoint{Binding: b, Sequence: 3, Commit: hash("outer")[:40], Record: hash("record"),
		Policy: hash("policy"), Revision: 1, Epoch: 1, Tip: v.Range().Tip.String()}
	if v.Range().Base.Valid() {
		head.Sequence++
	}
	pin := clonejournal.Pin{Binding: b, Minimum: head, Checkout: id, Approval: hash("invitation"),
		Branch: "refs/heads/team/accepted", Grant: evidence.Grant{Recipient: hash("recipient"), Access: "reader"}}
	j := clonejournal.Journal{Dir: privateDir(t), Pin: pin, Anchor: &slot{}, Now: clock}
	s, err := j.Create(ctx, func(_ context.Context, p clonejournal.Pin) error {
		if p != pin {
			return privateFailure
		}
		return nil
	})
	must(t, err)
	s, err = j.Receive(ctx, s.Generation, func(_ context.Context, floor wire.RestrictiveFloor, _ clonejournal.Keep) (clonejournal.Audit, error) {
		if floor.OID != head.Commit || floor.ID != head.Record {
			t.Fatal("changed floor")
		}
		return clonejournal.Audit{Floor: head, Head: head, Digest: hash("audit"), PolicyExpires: 300}, nil
	})
	must(t, err)
	return j, s.Generation, Approval{Pin: pin, Observed: s.Observed, Destination: dest, Attempt: hash("attempt")[:32],
		Operation: v.OperationID(), Range: v.Range(), Expires: 160}
}

func read(t *testing.T, j clonejournal.Journal) clonejournal.State {
	t.Helper()
	s, err := j.Read(t.Context())
	must(t, err)
	return s
}

func reject(t *testing.T, s clonejournal.State, err, want error) {
	t.Helper()
	if s.Generation != 0 || !errors.Is(err, want) || strings.Contains(err.Error(), privateFailure.Error()) {
		t.Fatalf("got %v, want zero state and %v", err, want)
	}
}
