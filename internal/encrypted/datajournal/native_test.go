//go:build ed25519lab && ((darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android))

package datajournal

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/labsign"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/usr/bin/git", append([]string{"--no-lazy-fetch", "--no-replace-objects", "-c", "core.hooksPath=/dev/null", "-c", "maintenance.auto=false", "-c", "gc.auto=0", "-c", "protocol.allow=never"}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=E6 Synthetic", "GIT_COMMITTER_NAME=E6 Synthetic", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_EMAIL=test@example.invalid"}
	out, err := cmd.Output()
	must(t, err)
	return strings.TrimSpace(string(out))
}

func commit(t *testing.T, dir, format string) gitraw.OID {
	t.Helper()
	git(t, dir, "add", "--all")
	git(t, dir, "commit", "-q", "--no-gpg-sign", "-m", "Synthetic D fixture")
	oid, err := gitraw.ParseOID(gitraw.ObjectFormat(format), git(t, dir, "rev-parse", "HEAD"))
	must(t, err)
	return oid
}

// Use a real audited incremental bundle and a locally signed D. The parent
// checkpoint, membership and subsequent read-back are synthetic projections.
// No remote, authorization or policy publication participates.
func TestNativeIncrementalD(t *testing.T) {
	if os.Getenv("ENGRAM_TEST_NATIVE_CROSS") != "1" {
		t.Skip("requires explicit native opt-in")
	}
	t.Setenv("PATH", "/usr/bin:/bin")
	ctx := t.Context()
	rawPin, err := hex.DecodeString(os.Getenv("ENGRAM_ED25519_LAB_SHA256"))
	if err != nil || len(rawPin) != 32 {
		t.Fatal("missing lab pin")
	}
	admin, key, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	clear(key)
	profile, err := labsign.NewNative(ctx, admin, os.Getenv("ENGRAM_ED25519_LAB_HELPER"), [32]byte(rawPin), 3*time.Second)
	must(t, err)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	defer clear(key)
	provider, err := ageprovider.Open(ctx, os.Getenv("ENGRAM_TEST_AGE_DIR"))
	must(t, err)
	identity, recipient, err := provider.Generate(ctx)
	must(t, err)
	defer clear(identity)
	encrypt := func(ctx context.Context, in io.Reader, out io.Writer) error {
		b, err := provider.Encrypt(ctx, ageprovider.Data, []string{recipient}, io.NopCloser(in))
		if err != nil {
			return err
		}
		_, err = out.Write(b)
		return err
	}
	decrypt := func(ctx context.Context, in io.Reader, out io.Writer) error {
		b, err := provider.Decrypt(ctx, ageprovider.Data, 1, identity, io.NopCloser(in))
		if err != nil {
			return err
		}
		defer clear(b)
		_, err = out.Write(b)
		return err
	}
	for _, pair := range [][2]string{{"sha1", "sha256"}, {"sha256", "sha1"}} {
		inner, outer := pair[0], pair[1]
		t.Run(inner+"-in-"+outer, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			git(t, dir, "init", "-q", "--template=", "--object-format="+inner, "-b", "local")
			must(t, os.CopyFS(dir, os.DirFS("../../../examples/minimal")))
			base := commit(t, dir, inner)
			codec := bundle.Codec{Scratch: t.TempDir(), Limits: bundle.SyntheticLimits()}
			must(t, os.Chmod(codec.Scratch, 0700))
			b := evidence.Binding{Channel: short("native"), Root: digest(admin), Destination: hash("synthetic"), Ref: "refs/heads/outer", Inner: inner, Outer: outer}
			parent := evidence.Checkpoint{Binding: b, Sequence: 3, Commit: object(outer, "D1"), Record: hash("D1 record"), Policy: hash("P1"), Revision: 1, Epoch: 1, Tip: base.String()}
			binding := bundle.Binding{Channel: b.Channel, Policy: parent.Policy, Writer: digest(pub)}
			pack := func(base, tip gitraw.OID) (*bundle.Verified, *bundle.Sealed) {
				t.Helper()
				v, err := codec.Export(ctx, dir, base, tip)
				must(t, err)
				s, err := codec.Seal(ctx, v, binding, encrypt)
				must(t, err)
				return v, s
			}
			verify := func(s *bundle.Sealed, prev *bundle.Verified) *bundle.Verified {
				t.Helper()
				opened, err := codec.Open(ctx, binding, s.Parts, decrypt)
				must(t, err)
				v, err := codec.Verify(ctx, opened, prev, nil)
				must(t, err)
				if v.OperationID() != s.OperationID() {
					t.Fatal("operation changed")
				}
				return v
			}
			_, first := pack(gitraw.OID{}, base)
			previous := verify(first, nil)
			if _, err := RangeOf(previous.Range()); err != ErrInvalid {
				t.Fatal("admitted initial package")
			}
			must(t, os.WriteFile(filepath.Join(dir, "fixture.bin"), []byte{0, 255, 1, 13, 10}, 0600))
			tip := commit(t, dir, inner)
			exported, sealed := pack(base, tip)
			record := wire.Record{Binding: wire.Binding{Channel: b.Channel, Ref: b.Ref, Outer: b.Outer}, Sequence: 4, Parent: parent.Commit, Previous: parent.Record,
				Kind: wire.Data, Revision: parent.Revision, Epoch: parent.Epoch, Policy: parent.Policy}
			envelope := outergit.Envelope{Kind: outergit.Data, Payloads: map[string][]byte{}}
			for _, part := range sealed.Parts {
				record.Files = append(record.Files, wire.File{Path: part.Path, Size: part.Length, SHA256: part.Digest})
				envelope.Payloads[part.Path] = part.Data
			}
			raw, sig, err := profile.Sign(ctx, record, pub, func(_ context.Context, kind string, raw []byte) ([]byte, error) {
				if kind != wire.Data {
					return nil, failure
				}
				return ed25519.Sign(key, raw), nil
			})
			must(t, err)
			envelope.Record, envelope.Signature = raw, sig
			checked := verify(sealed, previous)
			c, err := DataChild(parent, envelope, binding.Writer, checked)
			must(t, err)
			span, err := RangeOf(exported.Range())
			must(t, err)
			if c.Range != span || c.Operation != sealed.OperationID() || c.Head.Tip != tip.String() {
				t.Fatal("changed audited range")
			}

			p := Pin{b, hash("local"), "refs/heads/local"}
			a := Authority{Grant: hash("one-use"), Limits: hash("limits"), Member: hash("member"), Writer: binding.Writer, Expires: 400, Freshness: Continuity, MaxAttempts: 1}
			f := &fixture{host: &host{now: 100, pin: p}, v: &vault{},
				r: Request{Attempt: short("lab"), Mode: Ordinary, Authority: a, Tip: tip.String()},
				p: Proposal{View: View{parent, 400, a.Member, a.Writer, hash(recipient), hash("parent audit")}, Child: c, Audit: hash("D audit")}}
			_, err = f.journal().Create(ctx)
			must(t, err)
			f.prepare(t)
			f.dispatch(t)
			if f.restart(t).Last().Child != c || bytes.Contains(f.v.raw, identity) || bytes.Contains(f.v.raw, key) {
				t.Fatal("bad private state")
			}
			reopened := verify(sealed, previous)
			actual, err := DataChild(parent, envelope, binding.Writer, reopened)
			must(t, err)
			done, err := f.reconcile(t, f.receipt(actual))
			must(t, err)
			if done.Last().Phase != Confirmed || git(t, dir, "rev-parse", "HEAD") != tip.String() || git(t, dir, "remote") != "" {
				t.Fatal("unexpected effect")
			}
			if _, err = DataChild(parent, envelope, binding.Writer, exported); err != ErrInvalid {
				t.Fatal("unsigned local range admitted")
			}
			envelope.Payloads[sealed.Parts[0].Path][0] ^= 1
			if _, err = DataChild(parent, envelope, binding.Writer, reopened); err != ErrInvalid {
				t.Fatal("changed ciphertext admitted")
			}
		})
	}
}
