//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/keyvault"
	"github.com/ontopix/engram/internal/encrypted/labsign"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/securestate"
)

func TestRootStageRejectsUnboundPlan(t *testing.T) {
	home := replayDir(t)
	valid := GitHubRootPlan{
		Home: home, Store: replayDir(t), Directory: replayDir(t),
		Remote: "https://github.com/example/pilot.git", Owner: strings.Repeat("a", 64),
		Plaintext: strings.Repeat("b", 40), Accepted: strings.Repeat("c", 40),
	}
	for _, edit := range []func(*GitHubRootPlan){
		func(p *GitHubRootPlan) { p.Accepted = p.Plaintext },
		func(p *GitHubRootPlan) { p.Plaintext = "main" },
		func(p *GitHubRootPlan) { p.Owner = "" },
		func(p *GitHubRootPlan) { p.Remote = "https://other.invalid/example/pilot.git" },
		func(p *GitHubRootPlan) { p.Remote = "https://user@github.com/example/pilot.git" },
		func(p *GitHubRootPlan) { p.Directory = home },
		func(p *GitHubRootPlan) { p.Directory = filepath.Join(home, "subdir") },
		func(p *GitHubRootPlan) { p.Store = "." },
	} {
		p := valid
		edit(&p)
		if _, err := StageGitHubRoot(t.Context(), p, make([]byte, 32)); !errors.Is(err, ErrConflict) {
			t.Fatal("invalid staging plan", err)
		}
	}
}

func TestNativeOfflineRootStage(t *testing.T) {
	if os.Getenv("ENGRAM_AGE_DIR") == "" || os.Getenv("ENGRAM_ED25519_HELPER") == "" {
		t.Skip("requires native providers")
	}
	ctx := t.Context()
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("HOME", replayDir(t))
	t.Setenv("XDG_CONFIG_HOME", replayDir(t))
	t.Setenv("SSH_AUTH_SOCK", "")
	t.Setenv("ENGRAM_HTTPS_TOKEN_ENV", "")
	master := make([]byte, 32)
	rand.Read(master)
	defer clear(master)
	home, dir := replayDir(t), replayDir(t)
	pub := filepath.Join(replayDir(t), "owner.pub")
	created, err := Run(ctx, Request{Action: "encrypted.identity", Home: home, Out: pub}, master)
	replayOK(t, err)
	file, err := os.ReadFile(pub)
	replayOK(t, err)
	if hash(file) != created.Fingerprint {
		t.Fatal("bad owner proof")
	}
	p := GitHubRootPlan{Home: home, Store: dir, Directory: replayDir(t), Remote: "https://github.com/example/pilot.git", Owner: created.Fingerprint}
	git := func(args ...string) string { return replayGit(t, dir, args...) }
	git("init", "-q", "--template=", "--object-format=sha1", "-b", "main")
	git("config", "--local", "user.name", "Synthetic")
	git("config", "--local", "user.email", "synthetic@example.invalid")
	replayOK(t, os.CopyFS(dir, os.DirFS("../../../examples/minimal")))
	git("add", "--all")
	git("commit", "-qm", "source")
	p.Plaintext = git("rev-parse", "HEAD")
	keyDir := filepath.Join(dir, ".engram", "pubkeys")
	replayOK(t, os.Mkdir(keyDir, 0700))
	replayOK(t, os.WriteFile(filepath.Join(keyDir, "owner.pub"), file, 0600))
	commit := func() {
		git("add", "--all")
		git("commit", "--amend", "-qm", "only root changes")
		p.Accepted = git("rev-parse", "HEAD")
	}
	git("add", "--all")
	git("commit", "-qm", "owner")
	p.Accepted = git("rev-parse", "HEAD")
	status := func() Result {
		res, err := Run(ctx, Request{Action: "encrypted.status", Home: home}, master)
		replayOK(t, err)
		return res
	}
	refuse := func(plan GitHubRootPlan) {
		t.Helper()
		if receipt, err := StageGitHubRoot(ctx, plan, master); err == nil || receipt != (StagedRoot{}) {
			t.Fatal("staged unapproved change")
		}
		if status().State != "unbound" {
			t.Fatal("changed home before validation")
		}
		if files, err := os.ReadDir(p.Directory); err != nil || len(files) != 0 {
			t.Fatal("wrote candidate before validation")
		}
	}
	bad := p
	bad.Owner = strings.Repeat("b", 64)
	refuse(bad)
	bad = p
	bad.Accepted = strings.Repeat("b", 40)
	refuse(bad)
	bad = p
	bad.Plaintext = strings.Repeat("a", 40)
	refuse(bad)
	note := filepath.Join(dir, "README.md")
	saved, err := os.ReadFile(note)
	replayOK(t, err)
	replayOK(t, os.WriteFile(note, append(bytes.Clone(saved), []byte("\nother change\n")...), 0600))
	commit()
	refuse(p)
	replayOK(t, os.WriteFile(note, saved, 0600))
	extra := filepath.Join(keyDir, "another.pub")
	replayOK(t, os.WriteFile(extra, sampleKey(t, "alice").Bytes(), 0600))
	commit()
	refuse(p)
	replayOK(t, os.Remove(extra))
	commit()
	receipt, err := StageGitHubRoot(ctx, p, master)
	replayOK(t, err)
	if !identifier(receipt.Candidate, 40) || !identifier(receipt.Digest, 64) {
		t.Fatal("missing staged commitment")
	}
	bare := filepath.Join(p.Directory, "outer.git")
	if replayGit(t, bare, "rev-parse", "refs/heads/main") != receipt.Candidate || replayGit(t, bare, "rev-list", "--count", "refs/heads/main") != "1" {
		t.Fatal("staging retained plaintext ancestry")
	}
	if git("rev-parse", "HEAD") != p.Accepted || git("remote") != "" || git("status", "--porcelain") != "" {
		t.Fatal("unexpected local mutation")
	}
	if st := status(); !st.Recovery || st.Pin != "" || st.State != "pending" {
		t.Fatal("local bytes promoted to remote observation")
	}
	if _, err = StageGitHubRoot(ctx, p, master); err == nil {
		t.Fatal("second root")
	}
	if _, err = Run(ctx, Request{Action: "encrypted.push", Home: home}, master); !errors.Is(err, ErrPending) {
		t.Fatal("pending publication not blocked", err)
	}
	confirmTestFlight(t, ctx, p, receipt, master)
	if st := status(); st.Recovery || st.Pin != receipt.Candidate || st.State != "bound" {
		t.Fatal("exact simulated inclusion not retained across reopen")
	}
}

// Inspect the sealed intent without contacting GitHub. An observed
// different child cannot settle the migration, even under the same key.
func confirmTestFlight(t *testing.T, ctx context.Context, p GitHubRootPlan, r StagedRoot, master []byte) {
	st, err := securestate.Open(ctx, p.Home)
	replayOK(t, err)
	defer st.Close()
	data, err := st.Read(stateName)
	replayOK(t, err)
	cleartext, err := keyvault.Unseal(master, "engram-scoped/v1/"+p.Owner, data)
	replayOK(t, err)
	defer clear(cleartext)
	var cp checkpoint
	want := flight{Candidate: r.Candidate, Digest: r.Digest, Inner: p.Accepted}
	if !canonical(cleartext, &cp) || cp.Pending == nil || *cp.Pending != want || cp.Anchor.Pair != p.Owner || cp.Physical != ([32]byte{}) || cp.Pin != "" || cp.Remote != p.Remote || cp.Root != p.Store || cp.Ref != "refs/heads/main" {
		t.Fatal("flight evidence mismatch")
	}
	age, err := ageprovider.Open(ctx, os.Getenv("ENGRAM_AGE_DIR"))
	replayOK(t, err)
	keys, err := keyvault.Open(ctx, filepath.Join(p.Home, "identity"), master, age)
	replayOK(t, err)
	defer keys.Destroy()
	pin, err := hex.DecodeString(os.Getenv("ENGRAM_ED25519_SHA256"))
	replayOK(t, err)
	profile, err := labsign.NewNative(ctx, keys.Public.Writer, os.Getenv("ENGRAM_ED25519_HELPER"), [32]byte(pin), 5*time.Second)
	replayOK(t, err)
	s := session{state: cp, store: st, master: master, old: data, keys: keys, profile: profile}
	if !s.bound(ctx) {
		t.Fatal("missing protected checkout marker")
	}
	if _, err = s.settle(history{{id: strings.Repeat("f", 40), record: record{Author: cp.Anchor}}}); !errors.Is(err, ErrPending) || s.state.Pending == nil {
		t.Fatal("accepted a different candidate")
	}
	// Substitute the isolated test receiver for the GitHub service only
	// in this fixture. Authenticate its complete response from scratch.
	id, err := localbare.IdentifyPersistent(ctx, p.Directory, s.binding())
	replayOK(t, err)
	tr, err := localbare.OpenPersistent(ctx, p.Directory, s.binding(), id)
	replayOK(t, err)
	s.client = outergit.Client{Binding: s.binding(), Transport: tr}
	line, err := s.observe(ctx, r.Candidate)
	replayOK(t, err)
	if confirmed, err := s.settle(line); err != nil || !confirmed || s.state.Pending != nil {
		t.Fatal("verified migration could not be reconciled", err)
	}
}
