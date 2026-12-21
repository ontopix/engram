//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
)

// All repositories, keys, witnesses, role bindings and clocks in this file
// belong to a disposable single-machine test. No existing store is opened.
func git(t *testing.T, dir string, args ...string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/usr/bin/git", append([]string{"--no-lazy-fetch", "--no-replace-objects", "-c", "core.hooksPath=/dev/null", "-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=", "GIT_TERMINAL_PROMPT=0", "GIT_AUTHOR_NAME=E4 Synthetic", "GIT_COMMITTER_NAME=E4 Synthetic", "GIT_AUTHOR_EMAIL=author@example.invalid", "GIT_COMMITTER_EMAIL=author@example.invalid"}
	out, err := cmd.Output()
	must(t, err)
	return out
}

func makeSource(t *testing.T, inner string) (string, gitraw.OID) {
	t.Helper()
	dir := private(t)
	git(t, dir, "init", "-q", "--template=", "--object-format="+inner, "-b", "local")
	// Copy only the six named regular files from the pinned synthetic example.
	files := []string{".engram/root.yaml", ".engram/schemas/note@v1.md", "README.md", "topics/README.md", "topics/derived-state.md", "topics/why-files.md"}
	minimal, err := os.OpenRoot("../../../examples/minimal")
	must(t, err)
	defer minimal.Close()
	for _, f := range files {
		info, err := minimal.Lstat(f)
		must(t, err)
		if !info.Mode().IsRegular() {
			t.Fatal("unexpected example entry")
		}
		b, err := minimal.ReadFile(f)
		must(t, err)
		path := filepath.Join(dir, f)
		must(t, os.MkdirAll(filepath.Dir(path), 0700))
		must(t, os.WriteFile(path, b, 0600))
	}
	git(t, dir, "add", "--all")
	git(t, dir, "commit", "-q", "--no-gpg-sign", "-m", "E4 private initial message")
	mere := filepath.Join(dir, "private-attachment.bin")
	must(t, os.WriteFile(mere, bytes.Repeat([]byte{0, 255, 1, 13, 10}, 300), 0600))
	git(t, dir, "add", "--", "private-attachment.bin")
	git(t, dir, "commit", "-q", "--no-gpg-sign", "-m", "Private synthetic attachment")
	f, err := os.OpenFile(filepath.Join(dir, "topics/why-files.md"), os.O_WRONLY|os.O_APPEND, 0)
	must(t, err)
	_, err = f.WriteString("\nE4 private editorial marker.\n")
	must(t, err)
	must(t, f.Close())
	git(t, dir, "add", "--", "topics/why-files.md")
	git(t, dir, "commit", "-q", "--no-gpg-sign", "-m", "E4 editorial update")
	tip, err := gitraw.ParseOID(gitraw.ObjectFormat(inner), strings.TrimSpace(string(git(t, dir, "rev-parse", "HEAD"))))
	must(t, err)
	return dir, tip
}

func checkClean(t *testing.T, dir, tip string) {
	t.Helper()
	s, err := managedread.Open(t.Context(), dir)
	must(t, err)
	a, err := s.AuditAccepted(t.Context())
	must(t, err)
	status, err := s.Status(t.Context())
	must(t, err)
	if a.Validation.HasErrors() || len(status.Staged)+len(status.Unstaged) != 0 || status.Upstream != nil ||
		strings.TrimSpace(string(git(t, dir, "rev-parse", "HEAD"))) != tip || len(git(t, dir, "remote")) != 0 {
		t.Fatal("unexpected checkout or audit")
	}
}

func compareCheckouts(t *testing.T, a, b string) {
	t.Helper()
	if !bytes.Equal(git(t, a, "ls-files", "-s"), git(t, b, "ls-files", "-s")) {
		t.Fatal("index mismatch")
	}
	inventory := git(t, a, "rev-list", "--objects", "--no-object-names", "HEAD")
	if !bytes.Equal(inventory, git(t, b, "rev-list", "--objects", "--no-object-names", "HEAD")) {
		t.Fatal("reachable objects differ")
	}
	for _, oid := range strings.Fields(string(inventory)) {
		kind := strings.TrimSpace(string(git(t, a, "cat-file", "-t", oid)))
		if !bytes.Equal(git(t, a, "cat-file", kind, oid), git(t, b, "cat-file", kind, oid)) {
			t.Fatal("object mismatch")
		}
	}
	for _, raw := range bytes.Split(git(t, a, "ls-files", "-z"), []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		expected, err := os.ReadFile(filepath.Join(a, string(raw)))
		must(t, err)
		actual, err := os.ReadFile(filepath.Join(b, string(raw)))
		must(t, err)
		if !bytes.Equal(expected, actual) {
			t.Fatal("worktree mismatch")
		}
	}
}

type additionalWriter struct {
	signing  ed25519.PrivateKey
	material Material
}

type fixture struct {
	additional     *additionalWriter
	spent          []string
	cfg            Config
	publisher      *Reader
	admin, writer  ed25519.PrivateKey
	member, author Material
	custodian      []byte
	origin         string
	export         *bundle.Verified
	expires        int64
}

func fixtureFor(t *testing.T, inner, outer string) *fixture {
	t.Helper()
	ctx := t.Context()
	if os.Getenv("ENGRAM_TEST_NATIVE_CROSS") != "1" {
		t.Skip("requires explicit native laboratory opt-in")
	}
	digest, err := hex.DecodeString(os.Getenv("ENGRAM_ED25519_LAB_SHA256"))
	if err != nil || len(digest) != 32 {
		t.Fatal("missing point checker pin")
	}
	pub, admin, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	_, writer, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	t.Cleanup(func() { clear(admin); clear(writer) })
	bare := private(t)
	binding := evidence.Binding{Channel: nonce(), Root: hash(pub), Destination: hash([]byte(bare)), Ref: "refs/heads/engram", Outer: outer, Inner: inner}
	pin, err := localbare.Create(ctx, bare, outergit.Binding{Destination: sha256.Sum256([]byte(bare)), Format: gitraw.ObjectFormat(outer), Ref: binding.Ref})
	must(t, err)
	cfg := Config{Binding: binding, Root: pub, Bare: bare, Identity: pin, AgeDir: os.Getenv("ENGRAM_TEST_AGE_DIR"), PointHelper: os.Getenv("ENGRAM_ED25519_LAB_HELPER"), PointPin: [32]byte(digest), Scratch: private(t)}
	r, err := Open(ctx, cfg)
	must(t, err)
	// Separate synthetic owners. The custodian has no normal reader grant.
	makeMember := func(role access.Role) Material {
		key, recipient, err := r.age.Generate(ctx)
		must(t, err)
		t.Cleanup(func() { clear(key) })
		return Material{Identity: key, Retired: []access.Retirement{}, Grant: evidence.Grant{Recipient: hash([]byte(recipient)), Access: string(role)}}
	}
	member, author := makeMember(access.Reader), makeMember(access.Writer)
	custodian, _, err := r.age.Generate(ctx)
	must(t, err)
	t.Cleanup(func() { clear(custodian) })
	dir, tip := makeSource(t, inner)
	handle, err := os.Open(dir)
	must(t, err)
	must(t, syscall.Flock(int(handle.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	t.Cleanup(func() { handle.Close() })
	checkClean(t, dir, tip.String())
	exported, err := r.data.Export(ctx, dir, gitraw.OID{}, tip)
	must(t, err)
	return &fixture{cfg: cfg, publisher: r, admin: admin, writer: writer, member: member, author: author, custodian: custodian, origin: dir, export: exported, expires: time.Now().Unix() + 600}
}

// Creation and invitation use different external anchor slots.
func (f *fixture) createJournal(t *testing.T, scope string) (clonejournal.Journal, clonejournal.State) {
	t.Helper()
	p := clonejournal.Pin{Binding: f.cfg.Binding, Creation: true, Branch: "refs/heads/local", Checkout: hash([]byte(f.origin)), Approval: scope}
	j := journal(t, p)
	state, err := j.Create(t.Context(), func(ctx context.Context, pin clonejournal.Pin) error {
		if pin != p || pin.Binding.Root != hash(f.admin.Public().(ed25519.PublicKey)) {
			return ErrTrust
		}
		return ctx.Err()
	})
	must(t, err)
	return j, state
}
