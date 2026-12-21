//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package offlinepull

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/guard"
	"github.com/ontopix/engram/internal/hookexec"
	"github.com/ontopix/engram/internal/hooks"
	"github.com/ontopix/engram/internal/managedwrite"
	"github.com/ontopix/engram/internal/pullflow"
)

func (f *fixture) installReader(t *testing.T) {
	t.Helper()
	f.root = filepath.Join(privateDir(t), "reader")
	f.target.Root = f.root
	p, err := checkout.Stage(t.Context(), f.received, f.target.Span, f.root, f.target.Branch)
	must(t, err)
	must(t, p.Install(t.Context()))
}

func testRegistry(t *testing.T) *hooks.Registry {
	t.Helper()
	registry, err := hooks.NewRegistry(filepath.Join(privateDir(t), "trust.json"))
	must(t, err)
	return registry
}

func (f *fixture) accept(t *testing.T, registry *hooks.Registry, path string) {
	t.Helper()
	appendText(t, f.root, path, "Local")
	localGit(t, f.root, "add", "--", path)
	engine := managedwrite.New(hookexec.New(registry))
	result, err := engine.Commit(t.Context(), managedwrite.Request{Store: f.root, Message: "Local acceptance"})
	must(t, err)
	if !result.Created || result.Commit == nil || result.Ref != f.target.Branch {
		t.Fatal("missing managed commit")
	}
	f.target.Original, err = gitraw.ParseOID(f.base.Format(), *result.Commit)
	must(t, err)
}

func TestPrepareEncryptedWriterAndReplay(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t, gitraw.SHA256, false)
	f.installReader(t)
	index := read(t, f.root, ".git/index")
	const name, email = `Synthetic "Writer"`, "writer@example.invalid"
	must(t, pullflow.PrepareEncryptedWriter(ctx, f.root, name, email))
	config := read(t, f.root, ".git/config")
	repo, err := gitraw.Discover(ctx, f.root)
	must(t, err)
	state, err := guard.Inspect(ctx, repo)
	must(t, err)
	if state != guard.Unchanged || !bytes.Equal(index, read(t, f.root, ".git/index")) ||
		!bytes.Equal(guard.Program(), read(t, f.root, ".git/hooks/pre-commit")) ||
		localGit(t, f.root, "remote") != "" || *repo.Head != f.base {
		t.Fatal("provisioning changed the checkout or failed to install the guard")
	}
	if pullflow.PrepareEncryptedWriter(ctx, f.root, "Other", "another@example.invalid") == nil ||
		!bytes.Equal(config, read(t, f.root, ".git/config")) {
		t.Fatal("reprovisioned an existing writer")
	}
	registry := testRegistry(t)
	f.accept(t, registry, other)
	if localGit(t, f.root, "log", "-1", "--format=%an <%ae>") != name+" <"+email+">" {
		t.Fatal("wrong managed author")
	}
	local := read(t, f.root, other)
	f.change(t, "")
	index = read(t, f.root, ".git/index")
	if _, err := f.bridge.Run(ctx, Integrate, f.target, f.received, [32]byte{}); err != ErrBlocked {
		t.Fatalf("replay without a registry: %v", err)
	}
	f.untouched(t, index)
	f.bridge.Local = pullflow.EncryptedLab{Registry: registry}
	authorize := f.bridge.Authorize
	f.bridge.Authorize = func(ctx context.Context, d Decision) error {
		must(t, authorize(ctx, d))
		if d.Common != f.base || !slices.Equal(d.Transform, []gitraw.OID{f.target.Original}) {
			t.Fatal("missing original source")
		}
		return errors.New("no replay approval")
	}
	if _, err := f.bridge.Run(ctx, Integrate, f.target, f.received, [32]byte{}); err != ErrAuthority {
		t.Fatalf("unapproved replay: %v", err)
	}
	f.untouched(t, index)
	f.bridge.Authorize = authorize
	out := f.run(t, Integrate, [32]byte{}, "replayed")
	if out.Replayed != 1 || localGit(t, f.root, "rev-parse", "HEAD^") != out.Incoming.String() ||
		!bytes.Equal(local, read(t, f.root, other)) || !bytes.Equal(read(t, f.src, note), read(t, f.root, note)) ||
		!bytes.Equal(config, read(t, f.root, ".git/config")) {
		t.Fatal("managed replay lost a change or modified configuration")
	}
	f.clean(t, out.Head)
}

func TestPrepareEncryptedWriterRejectsOtherState(t *testing.T) {
	f := newFixture(t, gitraw.SHA1, false)
	const name, email = "Synthetic Writer", "writer@example.invalid"
	reject := func(n, e string) {
		t.Helper()
		config, index := read(t, f.root, ".git/config"), read(t, f.root, ".git/index")
		if pullflow.PrepareEncryptedWriter(t.Context(), f.root, n, e) == nil {
			t.Fatal("accepted a non-fresh installation or an invalid identity")
		}
		if !bytes.Equal(config, read(t, f.root, ".git/config")) || !bytes.Equal(index, read(t, f.root, ".git/index")) {
			t.Fatal("rejection changed the config or index")
		}
		for _, path := range []string{"config.lock", "hooks/pre-commit", "engram"} {
			if _, err := os.Lstat(filepath.Join(f.root, ".git", path)); !os.IsNotExist(err) {
				t.Fatalf("unexpected %s after rejection", path)
			}
		}
	}
	reject(name, email)
	f.installReader(t)
	reject("", email)
	reject(name, "invalid\n[remote \"x\"]")
	reject("Bad\x00Name", email)
	config := read(t, f.root, ".git/config")
	for _, extra := range []string{"[user]\nname = Existing", "[user]\nemail = owner@example.invalid",
		"[core]\nhooksPath = /dev/null", "[remote \"origin\"]\nurl = file:///synthetic",
		"[include]\npath = arbitrary", "[filter \"unsafe\"]\nclean = false"} {
		appendText(t, f.root, ".git/config", extra)
		reject(name, email)
		must(t, os.WriteFile(filepath.Join(f.root, ".git/config"), config, 0600))
	}
	hooksDir := filepath.Join(f.root, ".git/hooks")
	must(t, os.Mkdir(hooksDir, 0700))
	reject(name, email)
	must(t, os.Remove(hooksDir))
	appendText(t, f.root, other, "Working draft")
	reject(name, email)
	localGit(t, f.root, "add", other)
	reject(name, email)
}

func TestReaderAheadKeepsDisabledHooksAndNoIdentity(t *testing.T) {
	f := newFixture(t, gitraw.SHA1, false)
	f.installReader(t)
	before := read(t, f.root, ".git/config")
	// The fixture supplies a process-local author only for this local tip.
	appendText(t, f.root, other, "Local")
	f.target.Original = commit(t, f.root, "ahead")
	out := f.run(t, Integrate, [32]byte{}, "up-to-date")
	if out.Head != f.target.Original || out.Incoming != f.base || !bytes.Equal(before, read(t, f.root, ".git/config")) {
		t.Fatal("local-ahead changed the reader")
	}
	f.clean(t, out.Head)
}

func TestRemoteOrConfigChangeStopsBeforeImport(t *testing.T) {
	f := newFixture(t, gitraw.SHA1, false)
	f.change(t, "")
	config := read(t, f.root, ".git/config")
	index := read(t, f.root, ".git/index")
	blocked := func() {
		t.Helper()
		if _, err := f.bridge.Run(t.Context(), Integrate, f.target, f.received, [32]byte{}); err != ErrBlocked {
			t.Fatalf("expected refusal, got %v", err)
		}
		f.untouched(t, index)
	}
	for _, entry := range []string{"[remote \"origin\"]\nurl = file:///synthetic", "[branch \"main\"]\nremote = origin",
		"[url \"file:///synthetic\"]\ninsteadOf = alias", "[credential]\nhelper = false", "[commit]\ngpgsign = true"} {
		appendText(t, f.root, ".git/config", entry)
		blocked()
		must(t, os.WriteFile(filepath.Join(f.root, ".git/config"), config, 0600))
	}
	f.bridge.Guard = func(context.Context, Decision) error {
		appendText(t, f.root, ".git/config", "[user]\nname = Changed")
		return nil
	}
	blocked()
}
