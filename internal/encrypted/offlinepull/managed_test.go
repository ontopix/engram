//go:build !ed25519lab && ((darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android))

package offlinepull

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/hookexec"
	"github.com/ontopix/engram/internal/initialize"
	"github.com/ontopix/engram/internal/managedwrite"
	"github.com/ontopix/engram/internal/pullflow"
)

func TestConventionalManagedCheckout(t *testing.T) {
	f := newFixture(t, gitraw.SHA1, false)
	f.root, f.src = privateDir(t), privateDir(t)
	f.target.Root = f.root
	must(t, os.CopyFS(f.root, os.DirFS("../../../examples/minimal")))
	registry := testRegistry(t)
	init := initialize.New(managedwrite.New(hookexec.New(registry)))
	result, err := init.Run(t.Context(), f.root, initialize.Options{Identity: &initialize.Identity{
		Name: "Managed Writer", Email: "writer@example.test",
	}})
	must(t, err)
	f.base, err = gitraw.ParseOID(gitraw.SHA1, *result.Accepted.Commit)
	must(t, err)
	f.target.Original = f.base
	f.received = nil
	f.target.Checkpoint.Sequence = 2
	must(t, os.CopyFS(f.src, os.DirFS(f.root)))
	f.receive(t, f.base)
	config := read(t, f.root, ".git/config")
	if pullflow.PrepareEncryptedWriter(t.Context(), f.root, "Other", "other@example.test") == nil {
		t.Fatal("overwrote a conventional managed store")
	}
	marker := filepath.Join(privateDir(t), "ran")
	for _, hook := range []string{"reference-transaction", "post-index-change", "post-checkout", "pre-push", "post-commit"} {
		must(t, os.WriteFile(filepath.Join(f.root, ".git/hooks", hook), []byte("#!/bin/sh\necho ran > '"+marker+"'\nexit 1\n"), 0700))
	}
	f.change(t, "")
	tip := f.run(t, Integrate, [32]byte{}, "fast-forwarded")
	if tip.Head != f.target.Span.Tip {
		t.Fatal("wrong fast-forward tip")
	}
	f.target.Original = tip.Head
	f.run(t, Integrate, [32]byte{}, "up-to-date")
	f.accept(t, registry, other)
	ahead := f.run(t, Integrate, [32]byte{}, "up-to-date")
	if ahead.Head != f.target.Original || ahead.Incoming != tip.Head ||
		!bytes.Equal(config, read(t, f.root, ".git/config")) || localGit(t, f.root, "remote") != "" {
		t.Fatal("lost a local change or mutated configuration")
	}
	f.clean(t, ahead.Head)

	// Diverge after the managed commit. The initialized writer already
	// has a guard and identity. Integration must not reprovision it.
	local := read(t, f.root, other)
	f.change(t, "")
	f.bridge.Local = pullflow.EncryptedLab{Registry: registry}
	replayed := f.run(t, Integrate, [32]byte{}, "replayed")
	if replayed.Replayed != 1 || localGit(t, f.root, "rev-parse", "HEAD^") != f.target.Span.Tip.String() ||
		localGit(t, f.root, "log", "-1", "--format=%an <%ae>") != "Managed Writer <writer@example.test>" ||
		!bytes.Equal(local, read(t, f.root, other)) || !bytes.Equal(read(t, f.src, note), read(t, f.root, note)) ||
		!bytes.Equal(config, read(t, f.root, ".git/config")) || localGit(t, f.root, "remote") != "" {
		t.Fatal("managed replay lost the authorized identity, edits or local configuration")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("a Git hook ran")
	}
	f.clean(t, replayed.Head)
}
