//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/keyvault"
	"github.com/ontopix/engram/internal/encrypted/offlinepull"
	"github.com/ontopix/engram/internal/encrypted/securestate"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/guard"
)

const replayNote = "topics/why-files.md"

func replayOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func replayDir(t *testing.T) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(t.TempDir())
	replayOK(t, err)
	replayOK(t, os.Chmod(p, 0700))
	return p
}

func replayGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/usr/bin/git", append([]string{"--no-optional-locks", "-c", "core.hooksPath=/dev/null", "-c", "maintenance.auto=false", "-c", "gc.auto=0", "-c", "protocol.allow=never"}, args...)...)
	cmd.Dir = root
	cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL="}
	out, err := cmd.Output()
	replayOK(t, err)
	return strings.TrimSpace(string(out))
}

func replayRead(t *testing.T, root, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, path))
	replayOK(t, err)
	return b
}

func replayEdit(t *testing.T, root, text string) {
	t.Helper()
	body := append(replayRead(t, root, replayNote), []byte("\n"+text+"\n")...)
	replayOK(t, os.WriteFile(filepath.Join(root, replayNote), body, 0600))
	replayGit(t, root, "add", "--", replayNote)
}

// Exercise a received incremental bundle with synthetic in-memory encryption.
// No transport is installed. Reload the sealed checkpoint for every request.
func replayFixture(t *testing.T, related bool) (*session, publication, *bundle.Verified) {
	t.Helper()
	return replayFixtureChange(t, related, false)
}

func replayFixtureChange(t *testing.T, related, keyChange bool) (*session, publication, *bundle.Verified) {
	t.Helper()
	ctx := t.Context()
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("HOME", replayDir(t))
	t.Setenv("XDG_CONFIG_HOME", replayDir(t))
	k := sampleKey(t, "alice")
	s := &session{
		req:    Request{Action: "encrypted.pull", Home: replayDir(t), Registry: filepath.Join(replayDir(t), "trust.json")},
		master: make([]byte, 32), keys: &keyvault.Keys{Public: keyvault.Public{Writer: k.Signing, Recipient: k.Recipient}},
		codec: bundle.Codec{Scratch: replayDir(t), Limits: bundle.SyntheticLimits()},
		state: checkpoint{Remote: "no-transport", Ref: "refs/heads/outer", Anchor: signing(k), Root: replayDir(t), Branch: "refs/heads/main"},
	}
	rand.Read(s.master)
	var err error
	s.store, err = securestate.Open(ctx, s.req.Home)
	replayOK(t, err)
	t.Cleanup(func() { clear(s.master); replayOK(t, s.store.Close()) })
	initialize := func(root, subject string) {
		replayGit(t, root, "init", "-q", "--template=", "-b", "main")
		replayGit(t, root, "config", "--local", "user.name", "Synthetic")
		replayGit(t, root, "config", "--local", "user.email", "synthetic@example.invalid")
		replayOK(t, os.CopyFS(root, os.DirFS("../../../examples/minimal")))
		replayOK(t, os.Mkdir(filepath.Join(root, ".engram/pubkeys"), 0700))
		replayOK(t, os.WriteFile(filepath.Join(root, ".engram/pubkeys/alice.pub"), k.Bytes(), 0600))
		replayGit(t, root, "add", "--all")
		replayGit(t, root, "commit", "-qm", subject)
	}
	src := replayDir(t)
	initialize(src, "base")
	root := s.state.Root
	if related {
		replayOK(t, os.CopyFS(root, os.DirFS(src)))
	} else {
		initialize(root, "independent")
	}
	if keyChange {
		const name = ".engram/pubkeys/bob.pub"
		replayOK(t, os.WriteFile(filepath.Join(root, name), sampleKey(t, "bob").Bytes(), 0600))
		replayGit(t, root, "add", "--", name)
	} else {
		replayEdit(t, root, "Local")
	}
	replayGit(t, root, "commit", "-qm", "local")
	repo, err := gitraw.Discover(ctx, root)
	replayOK(t, err)
	_, err = guard.Install(ctx, repo)
	replayOK(t, err)
	replayOK(t, s.mark(ctx))
	p := publication{record: record{Number: 2, Channel: strings.Repeat("a", 32), Destination: hash([]byte(s.state.Remote)),
		Ref: s.state.Ref, Author: s.member(), Roots: []signer{s.member()}}, id: strings.Repeat("b", 40), digest: hash([]byte("publication"))}
	replayOK(t, s.pin(p))
	var received *bundle.Verified
	for i := range 2 {
		var base gitraw.OID
		if i == 1 {
			base = received.Range().Tip
			replayEdit(t, src, "Incoming")
			replayGit(t, src, "commit", "-qm", "incoming")
		}
		source, err := gitraw.Discover(ctx, src)
		replayOK(t, err)
		v, err := s.codec.Export(ctx, src, base, *source.Head)
		replayOK(t, err)
		transfer := func(fn func([]byte, string, []byte) ([]byte, error)) func(context.Context, io.Reader, io.Writer) error {
			return func(_ context.Context, r io.Reader, w io.Writer) error {
				raw, err := io.ReadAll(r)
				if err != nil {
					return err
				}
				output, err := fn(s.master, "synthetic-replay", raw)
				if err != nil {
					return err
				}
				_, err = w.Write(output)
				return err
			}
		}
		sealed, err := s.codec.Seal(ctx, v, p.binding(), transfer(keyvault.Seal))
		replayOK(t, err)
		opened, err := s.codec.Open(ctx, p.binding(), sealed.Parts, transfer(keyvault.Unseal))
		replayOK(t, err)
		received, err = s.codec.Verify(ctx, opened, received, nil)
		replayOK(t, err)
	}
	return s, p, received
}

func reloadReplay(t *testing.T, s *session) {
	t.Helper()
	s.state, s.old = checkpoint{}, nil
	replayOK(t, s.load())
}

func TestScopedReplayRejectsKeyChangesBeforeMovingHead(t *testing.T) {
	s, p, v := replayFixtureChange(t, true, true)
	before := replayGit(t, s.state.Root, "rev-parse", "HEAD")
	index := replayRead(t, s.state.Root, ".git/index")
	if err := s.integrate(t.Context(), p, v); err != ErrConflict {
		t.Fatal("expected blocked key replay", err)
	}
	reloadReplay(t, s)
	current, err := s.accepted(t.Context(), false)
	if err != nil || current.String() != before || s.state.Replay != nil ||
		!bytes.Equal(index, replayRead(t, s.state.Root, ".git/index")) {
		t.Fatal("refusal must precede any replay or index change", err)
	}
}

func TestScopedReplayUnrelated(t *testing.T) {
	s, p, v := replayFixture(t, false)
	before := bytes.Clone(s.old)
	if err := s.integrate(t.Context(), p, v); !errors.Is(err, ErrConflict) {
		t.Fatalf("unrelated integration: %v", err)
	}
	reloadReplay(t, s)
	if !bytes.Equal(before, s.old) || s.state.Replay != nil {
		t.Fatal("unrelated history changed the protected checkpoint")
	}
}

func TestScopedReplayResolution(t *testing.T) {
	for _, action := range []offlinepull.Action{offlinepull.Abort, offlinepull.Continue} {
		t.Run(string(action), func(t *testing.T) {
			ctx := t.Context()
			s, p, v := replayFixture(t, true)
			root := s.state.Root
			original := replayGit(t, root, "rev-parse", "HEAD")
			local := replayRead(t, root, replayNote)
			if err := s.integrate(ctx, p, v); !errors.Is(err, ErrConflict) {
				t.Fatalf("expected retained conflict, got %v", err)
			}
			reloadReplay(t, s)
			if s.state.Replay == nil {
				t.Fatal("missing protected replay")
			}
			saved := *s.state.Replay
			target, err := saved.target()
			replayOK(t, err)
			if target.Original.String() != original || target.Span != v.Range() || target.OperationID != v.OperationID() ||
				target.Checkpoint.Commit != p.id || target.Checkpoint.Record != p.digest || !target.Scoped ||
				bytes.Contains(s.old, []byte(original)) || bytes.Contains(s.old, saved.ID[:]) {
				t.Fatal("wrong or unsealed replay target")
			}
			if err := s.integrate(ctx, p, v); err != ErrPending {
				t.Fatal("new integration admitted over an active replay")
			}
			s.req.Abort, s.req.Continue = action == offlinepull.Abort, action == offlinepull.Continue
			index := sha256.Sum256(replayRead(t, root, ".git/index"))
			incoming := replayRead(t, root, replayNote)
			replayEdit(t, root, "See [[topics/no-such-record]].")
			draft := replayRead(t, root, ".git/index")
			if _, err := s.applyReplay(ctx, action, target, nil, index); err != ErrConflict {
				t.Fatalf("changed index authorized: %v", err)
			}
			for _, mutate := range []func(*retainedReplay){
				func(r *retainedReplay) { r.ID[0] ^= 1 },
				func(r *retainedReplay) { r.Inventory[0] ^= 1 },
				func(r *retainedReplay) { r.Checkpoint.Policy = hash([]byte("other")) },
			} {
				mutate(s.state.Replay)
				if _, err := s.resolveReplay(ctx); err == nil {
					t.Fatal("unbound replay resolved")
				}
				reloadReplay(t, s)
			}
			if *s.state.Replay != saved || replayGit(t, root, "rev-parse", "main") != original ||
				!bytes.Equal(draft, replayRead(t, root, ".git/index")) {
				t.Fatal("failed resolution changed retained evidence or staged bytes")
			}
			want := "aborted"
			if action == offlinepull.Continue {
				if _, err := s.resolveReplay(ctx); err != ErrConflict {
					t.Fatalf("invalid resolution: %v", err)
				}
				reloadReplay(t, s)
				if s.state.Replay == nil || s.state.Replay.ID == saved.ID || s.state.Replay.Inventory != saved.Inventory {
					t.Fatal("rejected resolution did not retain the updated pair")
				}
				replayOK(t, os.WriteFile(filepath.Join(root, replayNote), incoming, 0600))
				replayEdit(t, root, "Approved resolution")
				want = "replayed"
			} else {
				s.req.Registry = "" // Discard needs no writer.
			}
			res, err := s.resolveReplay(ctx)
			replayOK(t, err)
			reloadReplay(t, s)
			head, err := s.accepted(ctx, false)
			replayOK(t, err)
			if res.State != want || res.Recovery || s.state.Replay != nil || s.state.Pin != p.id || s.state.Digest != p.digest {
				t.Fatal("incorrect terminal state or pin change")
			}
			if action == offlinepull.Abort {
				if head.String() != original || !bytes.Equal(local, replayRead(t, root, replayNote)) {
					t.Fatal("original not restored")
				}
			} else if replayGit(t, root, "rev-parse", "HEAD^") != v.Range().Tip.String() ||
				!bytes.Contains(replayRead(t, root, replayNote), []byte("Approved resolution")) {
				t.Fatal("staged resolution lost")
			}
			if _, err := s.resolveReplay(ctx); err == nil {
				t.Fatal("reused a completed replay")
			}
		})
	}
}

func TestScopedReplayRejectsAmbiguousRequestsAndOutcomes(t *testing.T) {
	s := &session{state: checkpoint{Replay: &retainedReplay{ID: [32]byte{1}}}}
	for _, req := range []Request{
		{Action: "encrypted.pull"},
		{Action: "encrypted.pull", Continue: true, Abort: true},
		{Action: "encrypted.sync", Continue: true},
		{Action: "encrypted.recover", Abort: true},
	} {
		s.req = req
		if _, err := s.resolveReplay(t.Context()); err != ErrConflict {
			t.Fatalf("ambiguous request: %v", err)
		}
	}
	original, err := gitraw.ParseOID(gitraw.SHA1, strings.Repeat("a", 40))
	replayOK(t, err)
	tip, err := gitraw.ParseOID(gitraw.SHA1, strings.Repeat("b", 40))
	replayOK(t, err)
	outer, err := gitraw.ParseOID(gitraw.SHA1, strings.Repeat("c", 40))
	replayOK(t, err)
	target := offlinepull.Target{Scoped: true, Original: original, Span: bundle.Range{Tip: tip}}
	target.Checkpoint.Commit = outer.String()
	for _, tc := range []struct {
		action offlinepull.Action
		state  string
		id     [32]byte
	}{
		{offlinepull.Integrate, "unknown", [32]byte{}},
		{offlinepull.Integrate, "conflict", [32]byte{}},
		{offlinepull.Continue, "rejected", [32]byte{}},
		{offlinepull.Continue, "up-to-date", [32]byte{}},
		{offlinepull.Continue, "aborted", [32]byte{}},
		{offlinepull.Abort, "replayed", [32]byte{}},
		{offlinepull.Abort, "aborted", [32]byte{1}},
	} {
		out := offlinepull.Result{State: tc.state, Outer: outer, Incoming: tip, Head: original, Replay: tc.id}
		if _, err := s.finishReplay(tc.action, target, out); err != ErrConflict || s.state.Replay == nil {
			t.Fatalf("accepted inconsistent outcome %s / %s", tc.action, tc.state)
		}
	}
}
