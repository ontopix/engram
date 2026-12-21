//go:build ed25519lab && ((darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android))

package datapublish

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Generated private source. No ambient Git configuration, templates,
// credentials, transport, signing agent or hooks.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	args = append([]string{"--no-lazy-fetch", "--no-replace-objects", "-c", "core.hooksPath=/dev/null", "-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)
	cmd := exec.CommandContext(t.Context(), "/usr/bin/git", args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_ALLOW_PROTOCOL=", "GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=E6", "GIT_COMMITTER_NAME=E6", "GIT_AUTHOR_EMAIL=e6@example.invalid", "GIT_COMMITTER_EMAIL=e6@example.invalid"}
	out, err := cmd.Output()
	must(t, err)
	return strings.TrimSpace(string(out))
}

type fixture struct {
	p                    *Publisher
	config               Config
	in                   Input
	root                 string
	now                  int64
	admin, writer, other ed25519.PrivateKey
	secrets              map[string][]byte
	d                    access.Directory
	calls                int
}

func key(t *testing.T) ed25519.PrivateKey {
	_, k, err := ed25519.GenerateKey(nil)
	must(t, err)
	t.Cleanup(func() { clear(k) })
	return k
}

func (f *fixture) generate(t *testing.T) string {
	k, recipient, err := f.p.age.Generate(t.Context())
	must(t, err)
	t.Cleanup(func() { clear(k) })
	f.secrets[recipient] = k
	return recipient
}

func (f *fixture) export(t *testing.T, base gitraw.OID) *bundle.Verified {
	t.Helper()
	format := gitraw.ObjectFormat(f.config.Binding.Inner)
	tip, err := gitraw.ParseOID(format, git(t, f.root, "rev-parse", "HEAD"))
	must(t, err)
	v, err := f.p.codec.Export(t.Context(), f.root, base, tip)
	must(t, err)
	return v
}

func (f *fixture) extend(t *testing.T, base gitraw.OID) *bundle.Verified {
	t.Helper()
	path := filepath.Join(f.root, "e6-private.bin")
	must(t, os.WriteFile(path, []byte("private attachment "+base.String()), 0600))
	git(t, f.root, "add", "--", "e6-private.bin")
	git(t, f.root, "commit", "-q", "--no-gpg-sign", "-m", "E6 private change")
	return f.export(t, base)
}

func native(t *testing.T, inner, outer string) *fixture {
	t.Helper()
	ctx := t.Context()
	t.Setenv("PATH", "/usr/bin:/bin")
	pin, err := hex.DecodeString(os.Getenv("ENGRAM_ED25519_LAB_SHA256"))
	if err != nil || len(pin) != 32 || os.Getenv("ENGRAM_ED25519_LAB_HELPER") == "" || os.Getenv("ENGRAM_TEST_AGE_DIR") == "" {
		t.Fatal("approved native providers and pin required")
	}
	f := &fixture{admin: key(t), writer: key(t), other: key(t), now: 100, secrets: make(map[string][]byte)}
	dst := outergit.Binding{Destination: sha256.Sum256([]byte("disposable destination")), Format: gitraw.ObjectFormat(outer), Ref: "refs/heads/e6"}
	root := f.admin.Public().(ed25519.PublicKey)
	b := evidence.Binding{Channel: digest([]byte("E6 channel"))[:32], Root: digest(root),
		Destination: hex.EncodeToString(dst.Destination[:]), Ref: dst.Ref, Outer: outer, Inner: inner}
	f.config = Config{
		Binding: b, Root: root, PointPin: [32]byte(pin), PointHelper: os.Getenv("ENGRAM_ED25519_LAB_HELPER"),
		AgeDir: os.Getenv("ENGRAM_TEST_AGE_DIR"), Bundle: bundle.Codec{Scratch: t.TempDir(), Limits: bundle.SyntheticLimits()},
		Limits: wire.Limits{Records: 12, Bytes: 1 << 20},
		Now:    func(context.Context) (int64, error) { return f.now, nil },
	}
	must(t, os.Chmod(f.config.Bundle.Scratch, 0700))
	f.p, err = Open(ctx, f.config)
	must(t, err)
	f.root = t.TempDir()
	git(t, f.root, "init", "-q", "--template=", "-b", "local", "--object-format="+inner)
	must(t, os.CopyFS(f.root, os.DirFS("../../../examples/minimal")))
	git(t, f.root, "add", "--all")
	git(t, f.root, "commit", "-q", "--no-gpg-sign", "-m", "E6 generated root")
	member := f.generate(t)
	writer := f.writer.Public().(ed25519.PublicKey)
	f.d = access.Directory{
		Scope: access.Scope{Channel: b.Channel, Revision: 1, Epoch: 1}, Recipient: f.generate(t), Recovery: f.generate(t), Expires: 600,
		Members: []access.Member{
			{Recipient: member, Role: access.Writer, WriterKey: hex.EncodeToString(writer)},
			{Recipient: f.generate(t), Role: access.Writer, WriterKey: hex.EncodeToString(f.other.Public().(ed25519.PublicKey))},
		},
	}
	f.in = Input{
		Parent: evidence.Checkpoint{Binding: b}, Destination: dst, Writer: writer, Identity: f.secrets[member],
		Grant: evidence.Grant{Recipient: digest([]byte(member)), Access: "writer"}, Retired: []access.Retirement{},
		Source: f.export(t, gitraw.OID{}), Attempt: digest([]byte("test attempt"))[:32], Scope: digest([]byte("locked synthetic source")),
		Expires: 800, SignData: func(_ context.Context, kind string, raw []byte) ([]byte, error) {
			f.calls++
			r, err := wire.ParseRecord(raw)
			if err != nil || r.Kind != wire.Data || kind != wire.Data || r.Binding != f.p.pin() {
				return nil, ErrDenied
			}
			return ed25519.Sign(f.writer, raw), nil
		},
	}
	f.in = f.policy(t, f.d)
	f.in = f.genesisData(t)
	return f
}

func (f *fixture) encrypt(t *testing.T, kind ageprovider.FileKind, recipients []string, src io.Reader) []byte {
	t.Helper()
	cipher, err := f.p.age.Encrypt(t.Context(), kind, recipients, io.NopCloser(src))
	must(t, err)
	return cipher
}

// Build independent synthetic line entries directly with the wire, age and
// Git codecs. There is no transport, controller journal or access ceremony.
func (f *fixture) appendEntry(t *testing.T, in Input, r wire.Record, files map[string][]byte, signer ed25519.PrivateKey) Input {
	t.Helper()
	h := in.Parent
	r.Binding, r.Sequence, r.Parent, r.Previous, r.Policy = f.p.pin(), h.Sequence+1, h.Commit, h.Record, h.Policy
	for _, path := range []string{"access.age", "keys.age", "parts/00000000"} {
		if b, ok := files[path]; ok {
			r.Files = append(r.Files, wire.File{Path: path, Size: int64(len(b)), SHA256: digest(b)})
		}
	}
	raw, sig, err := f.p.profile.Sign(t.Context(), r, signer.Public().(ed25519.PublicKey),
		func(_ context.Context, _ string, raw []byte) ([]byte, error) { return ed25519.Sign(signer, raw), nil })
	must(t, err)
	env := outergit.Envelope{Kind: outergit.Kind(r.Kind), Record: raw, Signature: sig, Payloads: files}
	oid, err := outergit.CommitID(in.Destination.Format, r.Parent, env)
	must(t, err)
	id, err := wire.RecordID(raw, sig)
	must(t, err)
	in.Line = append(slices.Clip(in.Line), outergit.Entry{ID: oid, Parent: r.Parent, Envelope: env})
	h.Sequence, h.Commit, h.Record = r.Sequence, oid, id
	h.Target, h.Deadline, h.Revision, h.Epoch = r.Target, r.Deadline, r.Revision, r.Epoch
	if r.Kind == wire.Policy {
		h.Policy = id
	}
	in.Parent = h
	return in
}

func (f *fixture) policy(t *testing.T, d access.Directory) Input {
	t.Helper()
	c, err := f.p.profile.Codec(f.p.age)
	must(t, err)
	dir, err := c.EncodeDirectory(t.Context(), d)
	must(t, err)
	defer clear(dir)
	accessFile := f.encrypt(t, ageprovider.SingleControl, []string{d.Recipient}, bytes.NewReader(dir))
	plain := make([]byte, 0, 512)
	plain = fmt.Appendf(plain, "engram-keyring/v1-draft.2\nchannel %s\nrevision %d\nepoch %d\nkey 1 %s\n",
		d.Channel, d.Revision, d.Epoch, f.secrets[f.d.Recipient])
	if d.Epoch == 2 {
		plain = fmt.Appendf(plain, "key 2 %s\n", f.secrets[d.Recipient])
	}
	defer clear(plain)
	var recipients []string
	for _, m := range d.Members {
		recipients = append(recipients, m.Recipient)
	}
	keys := f.encrypt(t, ageprovider.Keyring, append(recipients, d.Recovery), bytes.NewReader(plain))
	target, err := wire.PolicyTarget(accessFile, keys)
	must(t, err)
	h := f.in.Parent
	in := f.appendEntry(t, f.in, wire.Record{Kind: wire.Authorize, Revision: h.Revision, Epoch: h.Epoch, Target: target, Deadline: 200}, nil, f.admin)
	return f.appendEntry(t, in, wire.Record{Kind: wire.Policy, Revision: d.Revision, Epoch: d.Epoch},
		map[string][]byte{"access.age": accessFile, "keys.age": keys}, f.admin)
}

func (f *fixture) genesisData(t *testing.T) Input {
	t.Helper()
	h := f.in.Parent
	b := bundle.Binding{Channel: h.Channel, Policy: h.Policy, Writer: digest(f.in.Writer)}
	s, err := f.p.codec.Seal(t.Context(), f.in.Source, b, func(_ context.Context, src io.Reader, dst io.Writer) error {
		_, err := dst.Write(f.encrypt(t, ageprovider.Data, []string{f.d.Recipient}, src))
		return err
	})
	must(t, err)
	in := f.appendEntry(t, f.in, wire.Record{Kind: wire.Data, Revision: 1, Epoch: 1},
		map[string][]byte{s.Parts[0].Path: s.Parts[0].Data}, f.writer)
	in.Parent.Tip = in.Source.Range().Tip.String()
	return in
}
